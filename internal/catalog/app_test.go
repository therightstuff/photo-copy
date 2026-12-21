package catalog

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeCloud struct {
	objects map[string][]byte
	records map[string]Asset
	saveErr error
	started chan struct{}
}

func (c *fakeCloud) ValidateCatalog(ctx context.Context) error { return ctx.Err() }

func newFake() *fakeCloud {
	return &fakeCloud{objects: map[string][]byte{}, records: map[string]Asset{}}
}
func (c *fakeCloud) Ensure(ctx context.Context, a Asset, f *os.File) error {
	if c.started != nil {
		close(c.started)
		<-ctx.Done()
		return ctx.Err()
	}
	if _, ok := c.objects[a.Key]; !ok {
		if f == nil {
			return errors.New("no source")
		}
		b, err := io.ReadAll(f)
		if err != nil {
			return err
		}
		c.objects[a.Key] = b
	}
	return c.Verify(ctx, a)
}
func (c *fakeCloud) Verify(ctx context.Context, a Asset) error {
	b, ok := c.objects[a.Key]
	if !ok {
		return errors.New("object missing")
	}
	id, n, err := hashReader(ctx, bytes.NewReader(b))
	if err != nil {
		return err
	}
	if id != a.ID || n != a.Size {
		return errors.New("hash mismatch")
	}
	return nil
}
func (c *fakeCloud) Save(_ context.Context, a Asset, expected string) error {
	if c.saveErr != nil {
		return c.saveErr
	}
	if old, ok := c.records[a.ID]; ok && old.Revision != expected && old.Revision != a.Revision {
		return errors.New("metadata conflict")
	}
	c.records[a.ID] = a
	return nil
}
func (c *fakeCloud) List(_ context.Context, fn func(Asset) error) error {
	for _, a := range c.records {
		if err := fn(a); err != nil {
			return err
		}
	}
	return nil
}
func (c *fakeCloud) Read(_ context.Context, a Asset, _ string) (RemoteMedia, error) {
	b := c.objects[a.Key]
	return RemoteMedia{Body: io.NopCloser(bytes.NewReader(b)), Length: int64(len(b)), Type: mediaType(a.Name)}, nil
}
func openTest(t *testing.T, c Cloud) *App {
	t.Helper()
	a, err := Open(context.Background(), Options{Workspace: t.TempDir(), Library: "test"}, c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	})
	return a
}
func waitJob(t *testing.T, a *App) {
	t.Helper()
	a.wg.Wait()
	if job := a.jobState(); job.Running {
		t.Fatal("job still running")
	}
}
func onlyItem(t *testing.T, a *App) Item {
	t.Helper()
	var items []Item
	if err := a.store.Each(func(i Item) error { items = append(items, i); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("got %d items", len(items))
	}
	return items[0]
}
func source(t *testing.T, a *App) Item {
	t.Helper()
	if err := os.WriteFile(filepath.Join(a.root.Name(), "photo.png"), []byte("synthetic media"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.discover(context.Background()); err != nil {
		t.Fatal(err)
	}
	return onlyItem(t, a)
}

func readySource(t *testing.T, a *App) Item {
	t.Helper()
	i := source(t, a)
	if err := a.review([]string{i.ID}, "ready"); err != nil {
		t.Fatal(err)
	}
	return onlyItem(t, a)
}

func TestMigrationResumesAfterDynamoFailureAndSurvivesRestart(t *testing.T) {
	c := newFake()
	a := openTest(t, c)
	i := source(t, a)
	if err := a.Edit([]string{i.ID}, "Family", []string{"Holiday", "holiday", " People "}); err != nil {
		t.Fatal(err)
	}
	c.saveErr = errors.New("injected DDB failure")
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	i = onlyItem(t, a)
	if i.Migrated || i.Error == "" || len(c.objects) != 1 || len(c.records) != 0 {
		t.Fatalf("partial state: %+v", i)
	}
	// Reopen the workspace after S3 succeeds but before retrying the catalog write.
	if err := a.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(a.opts.Workspace, destination(a.opts))
	if err != nil {
		t.Fatal(err)
	}
	a.store = reopened
	if pending := onlyItem(t, a); pending.Migrated || pending.Error == "" {
		t.Fatalf("lost pending state: %+v", pending)
	}
	c.saveErr = nil
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	i = onlyItem(t, a)
	if !i.Migrated || i.Dirty || i.Error != "" || len(c.objects) != 1 || !slices.Equal(i.Tags, []string{"holiday", "people"}) {
		t.Fatalf("retry state: %+v", i)
	}
	if err := a.Edit([]string{i.ID}, "", nil); err != nil {
		t.Fatal(err)
	}
	// Category history and partial-sync state survive a restart.
	if err := a.store.Close(); err != nil {
		t.Fatal(err)
	}
	a.store, err = OpenStore(a.opts.Workspace, destination(a.opts))
	if err != nil {
		t.Fatal(err)
	}
	i = onlyItem(t, a)
	if !i.Dirty || !i.Migrated {
		t.Fatalf("restart lost state: %+v", i)
	}
	categories, err := a.store.SavedCategories()
	if err != nil || !slices.Contains(categories, "Family") || len(i.Tags) != 0 {
		t.Fatalf("unexpected labels after restart: %v %v %v", categories, i.Tags, err)
	}
}

func TestRefreshFindsCloudOnlyMediaAndDetectsMissingObjects(t *testing.T) {
	c := newFake()
	a := openTest(t, c)
	i := readySource(t, a)
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	b := openTest(t, c)
	if err := b.Refresh(); err != nil {
		t.Fatal(err)
	}
	waitJob(t, b)
	remote := onlyItem(t, b)
	if !remote.Migrated || len(remote.Paths) != 0 || remote.Dirty {
		t.Fatalf("cloud-only: %+v", remote)
	}
	delete(c.objects, i.Key)
	if err := b.Refresh(); err != nil {
		t.Fatal(err)
	}
	waitJob(t, b)
	remote = onlyItem(t, b)
	if remote.Migrated || remote.Error == "" {
		t.Fatalf("missing object counted migrated: %+v", remote)
	}
}

func TestRefreshPreservesLocalLabelsAndRequiresExplicitConflictResolution(t *testing.T) {
	c := newFake()
	a := openTest(t, c)
	i := readySource(t, a)
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	if err := a.Edit([]string{i.ID}, "Local", []string{"remember"}); err != nil {
		t.Fatal(err)
	}
	remote := c.records[i.ID]
	remote.Category = "Remote"
	remote.Revision = "another-device"
	c.records[i.ID] = remote
	if err := a.Refresh(); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	i = onlyItem(t, a)
	if i.Category != "Local" || !i.Dirty || i.Error == "" {
		t.Fatalf("local edits lost: %+v", i)
	}
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	if c.records[i.ID].Category != "Remote" {
		t.Fatal("overwrote remote edits")
	}
	if err := a.Resolve(i.ID, true); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	if c.records[i.ID].Category != "Local" {
		t.Fatal("explicit local resolution not applied")
	}
}

func TestSelectedBatchAndModifiedSource(t *testing.T) {
	c := newFake()
	a := openTest(t, c)
	i := readySource(t, a)
	if err := os.WriteFile(filepath.Join(a.root.Name(), "other.png"), []byte("other synthetic media"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.discover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	if len(c.records) != 1 {
		t.Fatal("batch migrated unselected media")
	}
	delete(c.objects, i.Key)
	delete(c.records, i.ID)
	if err := os.WriteFile(filepath.Join(a.root.Name(), "photo.png"), []byte("changed media"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	if len(c.records) != 0 || len(c.objects) != 0 {
		t.Fatal("uploaded modified bytes under old hash")
	}
}

func TestCancellationSerializesOperationsAndCheckpoints(t *testing.T) {
	c := newFake()
	c.started = make(chan struct{})
	a := openTest(t, c)
	i := readySource(t, a)
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	<-c.started
	if err := a.Edit([]string{i.ID}, "blocked", nil); err == nil {
		t.Fatal("edit overlapped migration")
	}
	a.cancel()
	waitJob(t, a)
	if job := a.jobState(); !job.Cancelled || len(job.MigratingIDs) != 0 || job.Done != 0 || !strings.Contains(job.BatchCounts, "errors=0 successes=0 failures=0") {
		t.Fatalf("cancelled migration: %+v", job)
	}
	i = onlyItem(t, a)
	if i.Migrated || i.Error == "" || len(c.records) != 0 {
		t.Fatalf("cancel state: %+v", i)
	}
}

func TestImportTakeoutPublicWorkflowAndResume(t *testing.T) {
	a := openTest(t, nil)
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "takeout.zip"))
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	for _, name := range []string{"Takeout/Google Photos/Album/photo.png", "Takeout/Google Photos/Photos from 2024/photo.png"} {
		w, e := z.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = w.Write([]byte("synthetic PNG")); e != nil {
			t.Fatal(e)
		}
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = a.ImportTakeout(dir); err != nil {
			t.Fatal(err)
		}
		waitJob(t, a)
		if a.jobState().Error != "" {
			t.Fatal(a.jobState().Error)
		}
	}
	source, err := a.store.TakeoutDirectory()
	if err != nil || source != dir {
		t.Fatalf("source not remembered: %q %v", source, err)
	}
	i := onlyItem(t, a)
	if len(i.Paths) != 1 || i.Migrated {
		t.Fatalf("import result: %+v", i)
	}
}

func TestWorkspaceDestinationBinding(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, "one")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if other, e := OpenStore(dir, "two"); e == nil {
		_ = other.Close()
		t.Fatal("rebound destination")
	}
}

func TestOfflineWorkspaceCanBindOnceWithoutLosingLabels(t *testing.T) {
	dir := t.TempDir()
	opts := Options{Workspace: dir, Library: "test", Prefix: "photo-copy"}
	a, err := Open(context.Background(), opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	i := source(t, a)
	if err = a.Edit([]string{i.ID}, "Remembered", []string{"saved"}); err != nil {
		t.Fatal(err)
	}
	if err = a.Close(); err != nil {
		t.Fatal(err)
	}
	opts.Region = "us-east-1"
	opts.Bucket = "synthetic"
	opts.Table = "synthetic"
	a, err = Open(context.Background(), opts, newFake())
	if err != nil {
		t.Fatal(err)
	}
	if got := onlyItem(t, a); got.Category != "Remembered" {
		t.Fatal("lost offline labels")
	}
	if err = a.Close(); err != nil {
		t.Fatal(err)
	}
	opts.Bucket = "different"
	if other, e := Open(context.Background(), opts, newFake()); e == nil {
		_ = other.Close()
		t.Fatal("rebound cloud workspace")
	}
}

func TestFreshLocalImportAdoptsCloudLabelsWithoutFalseConflict(t *testing.T) {
	c := newFake()
	a := openTest(t, c)
	i := source(t, a)
	if err := a.Edit([]string{i.ID}, "Remote category", []string{"existing"}); err != nil {
		t.Fatal(err)
	}
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	b := openTest(t, c)
	source(t, b)
	if err := b.Refresh(); err != nil {
		t.Fatal(err)
	}
	waitJob(t, b)
	got := onlyItem(t, b)
	if got.Conflict || got.Dirty || got.Category != "Remote category" {
		t.Fatalf("fresh import did not adopt cloud metadata: %+v", got)
	}
}

func TestLocalLabelsOnNewDeviceConflictWithExistingCloudMetadata(t *testing.T) {
	c := newFake()
	a := openTest(t, c)
	i := readySource(t, a)
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	b := openTest(t, c)
	source(t, b)
	if err := b.Edit([]string{i.ID}, "Local category", nil); err != nil {
		t.Fatal(err)
	}
	if err := b.Refresh(); err != nil {
		t.Fatal(err)
	}
	waitJob(t, b)
	got := onlyItem(t, b)
	if !got.Conflict || got.Category != "Local category" {
		t.Fatalf("lost new local labels: %+v", got)
	}
	if err := b.Resolve(i.ID, false); err != nil {
		t.Fatal(err)
	}
	waitJob(t, b)
	got = onlyItem(t, b)
	if got.Conflict || got.Dirty || got.Category != "" {
		t.Fatalf("cloud resolution failed: %+v", got)
	}
}

func TestCanceledRefreshDoesNotRewriteLocalMigrationState(t *testing.T) {
	c := newFake()
	a := openTest(t, c)
	i := readySource(t, a)
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	delete(c.records, i.ID)
	a.cancel()
	if err := a.Refresh(); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	if !onlyItem(t, a).Migrated || a.jobState().Error == "" {
		t.Fatal("canceled refresh rewrote local state")
	}
}

func TestEmptyMediaCannotBeMigrated(t *testing.T) {
	c := newFake()
	a := openTest(t, c)
	if err := os.WriteFile(filepath.Join(a.root.Name(), "empty.png"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.discover(context.Background()); err != nil {
		t.Fatal(err)
	}
	i := onlyItem(t, a)
	if i.Error == "" {
		t.Fatal("empty media was not flagged")
	}
	if err := a.review([]string{i.ID}, "ready"); err != nil {
		t.Fatal(err)
	}
	if err := a.Migrate([]string{i.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	if onlyItem(t, a).Migrated || len(c.objects) != 0 || len(c.records) != 0 {
		t.Fatal("empty media was uploaded")
	}
}

func TestImportTakeoutJobLifecycleLogs(t *testing.T) {
	for _, scenario := range []string{"success", "failure", "cancelled", "deadline", "warnings"} {
		t.Run(scenario, func(t *testing.T) {
			a := openTest(t, nil)
			capture, err := os.CreateTemp(t.TempDir(), "logs")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = capture.Close() }()
			original := os.Stderr
			os.Stderr = capture
			defer func() { os.Stderr = original }()
			dir := t.TempDir()
			if scenario != "failure" {
				f, err := os.Create(filepath.Join(dir, "takeout.zip"))
				if err != nil {
					t.Fatal(err)
				}
				z := zip.NewWriter(f)
				if scenario == "warnings" {
					for name, data := range map[string]string{
						"Google Photos/Photos from 2024/photo.jpg":      "synthetic image",
						"Google Photos/Photos from 2024/photo.jpg.json": "invalid JSON",
					} {
						w, err := z.Create(name)
						if err != nil {
							t.Fatal(err)
						}
						if _, err := io.WriteString(w, data); err != nil {
							t.Fatal(err)
						}
					}
				}
				if err := z.Close(); err != nil {
					t.Fatal(err)
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "deadline" {
				ctx, stop := context.WithDeadline(a.ctx, time.Unix(1, 0))
				defer stop()
				a.ctx = ctx
			}
			if scenario == "cancelled" {
				a.cancel()
			}
			if err := a.ImportTakeout(dir); err != nil {
				t.Fatal(err)
			}
			waitJob(t, a)
			data, err := os.ReadFile(capture.Name())
			if err != nil {
				t.Fatal(err)
			}
			outcome := "failed; see Activity for details"
			if scenario == "warnings" {
				outcome = "completed with warnings"
			}
			if scenario == "success" {
				outcome = "completed successfully"
			}
			if scenario == "cancelled" || scenario == "deadline" {
				outcome = "cancelled"
			}
			logs := string(data)
			if !strings.HasPrefix(logs, "[catalog] Import Takeout started\n") || !strings.HasSuffix(logs, "[catalog] Import Takeout "+outcome+"\n") {
				t.Fatalf("missing job boundaries: %s", logs)
			}
		})
	}
}
