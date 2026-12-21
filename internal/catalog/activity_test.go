package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/briandeitte/photo-copy/internal/logging"
)

func TestImportActivityPreservesMediaWithMetadataWarnings(t *testing.T) {
	app := openTest(t, nil)
	const (
		host    = "127.0.0.1:8787"
		sidecar = `{"title":"Takeout title","photoTakenTime":{"timestamp":"1640000000"}}`
		// The ftyp is complete. The mdat declares more bytes than the ZIP entry contains.
		video = "\x00\x00\x00\x10ftypisom\x00\x00\x00\x00\x00\x00\x10\x00mdatshort"
		photo = "media without a JPEG SOI"
	)
	dir := takeoutFixture(t, map[string]string{
		"photo.jpg": photo, "photo.jpg.json": sidecar,
		"video.mp4": video, "video.mp4.json": sidecar,
	})
	settings, err := app.ConfigureSource("Synthetic", dir)
	if err != nil {
		t.Fatal(err)
	}
	handler := app.Handler(host)
	resp := request(handler, http.MethodPost, "/api/import", host, "http://"+host, "", "{}")
	if resp.Code != http.StatusAccepted {
		t.Fatalf("start import: %d %s", resp.Code, resp.Body)
	}
	waitJob(t, app)
	job := app.jobState()
	resp = request(handler, http.MethodGet, "/api/activity/"+job.ID+"/1", host, "", "", "")
	var log string
	if err := json.Unmarshal(resp.Body.Bytes(), &log); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"Extracting media [1/2] processing",
		"warnings=3 errors=0 successes=2 failures=0 skipped=0",
		"setting JPEG XMP metadata for photo.jpg:",
		"missing SOI marker",
		"setting MP4 metadata for video.mp4: processing MP4: EOF",
		"Import Takeout completed with warnings",
	} {
		if !strings.Contains(log, line) {
			t.Errorf("activity log missing %q: %s", line, log)
		}
	}
	for name, original := range map[string]string{"photo.jpg": photo, "video.mp4": video} {
		data, err := app.root.ReadFile(filepath.Join("sources", settings.Active, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != original {
			t.Errorf("%s: imported bytes changed from %d to %d bytes", name, len(original), len(data))
		}
	}
	if job.Error != "" || !strings.Contains(log, "extracted=2, skipped=0, failed=0, expected=2, warnings=3") ||
		!strings.Contains(log, "setting MP4 XMP metadata for video.mp4:") {
		t.Errorf("expected successful extraction with all metadata failures reported: %+v\n%s", job, log)
	}
}

func TestImportActivityAndWarningsSurviveDismissalAndRestart(t *testing.T) {
	opts := Options{Workspace: t.TempDir(), Library: "library"}
	open := func() *App {
		app, err := Open(context.Background(), opts, nil)
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	app := open()
	const host = "127.0.0.1:8787"
	call := func(method, path string, output any) {
		t.Helper()
		w := request(app.Handler(host), method, path, host, "http://"+host, "", "{}")
		if w.Code >= 300 {
			t.Fatalf("%s: %s", path, w.Body.String())
		}
		if output != nil {
			if err := json.Unmarshal(w.Body.Bytes(), output); err != nil {
				t.Fatal(err)
			}
		}
	}
	dir := takeoutFixture(t, map[string]string{"photo.png": "photo", "photo.png.json": "invalid JSON", "clean.png": "clean"})
	if _, err := app.ConfigureSource("Personal", dir); err != nil {
		t.Fatal(err)
	}
	call("POST", "/api/import", nil)
	waitJob(t, app)
	first := app.jobState()
	if first.Error != "" || first.Warnings != 1 || first.Done != 2 || first.Total != 2 || first.Pages != 1 {
		t.Fatalf("import: %+v", first)
	}
	var page struct{ Items []Item }
	call("GET", "/api/items?status=warnings", &page)
	if len(page.Items) != 1 || page.Items[0].Name != "photo.png" || page.Items[0].Error != "" || len(page.Items[0].Warnings) != 1 || !strings.Contains(page.Items[0].Warnings[0], "Personal / photo.png") {
		t.Fatalf("warnings: %+v", page)
	}
	id := page.Items[0].ID
	if err := app.Edit([]string{id}, "Travel", []string{"new"}); err != nil {
		t.Fatal(err)
	}
	call("POST", "/api/activity/"+first.ID+"/dismiss", nil)
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	app = open()
	defer func() {
		if err := app.Close(); err != nil {
			t.Error(err)
		}
	}()
	if job := app.jobState(); job.ID != first.ID || !job.Dismissed {
		t.Fatalf("dismissal lost: %+v", job)
	}
	call("POST", "/api/import", nil)
	waitJob(t, app)
	resumed := app.jobState()
	if resumed.Dismissed || resumed.Done != 2 || resumed.Total != 2 || !strings.Contains(resumed.Detail, "2 skipped") {
		t.Fatalf("resumed: %+v", resumed)
	}
	call("GET", "/api/items?status=warnings", &page)
	if len(page.Items) != 1 || len(page.Items[0].Warnings) != 1 || page.Items[0].ID != id {
		t.Fatalf("warning lost or duplicated: %+v", page)
	}
	var history []Job
	call("GET", "/api/activity", &history)
	if len(history) != 2 || history[0].ID != resumed.ID || history[1].ID != first.ID {
		t.Fatalf("history: %+v", history)
	}
	var text string
	call("GET", "/api/activity/"+first.ID+"/1", &text)
	for _, line := range []string{"Import Takeout started", "parsing JSON sidecar", "Import Takeout completed with warnings"} {
		if !strings.Contains(text, line) {
			t.Fatalf("missing %q in %s", line, text)
		}
	}
	var filtered filteredLogPage
	call("GET", "/api/activity/"+first.ID+"/1?level=warning", &filtered)
	if filtered.Page != 1 || filtered.Pages != 1 ||
		!strings.Contains(filtered.Text, "WARNING: parsing JSON sidecar") ||
		strings.Contains(filtered.Text, "Import Takeout started") {
		t.Fatalf("warning filter after restart: %+v", filtered)
	}
}

func TestActivityLogFiltersAcrossStoredPagesAndLiveTail(t *testing.T) {
	app := openTest(t, nil)
	const firstWarning = "WARNING: first warning\n"
	const laterError = "ERROR: later error\n"
	longMessage := strings.Repeat("w", 32<<10)
	longWarning := "WARNING: " + longMessage + "\n"
	ready := make(chan struct{})
	finish := make(chan struct{})
	defer close(finish)
	if err := app.start("Test operation", func(context.Context) error {
		log := logging.New(true, activityWriter{app})
		log.Warn("first warning")
		log.Info("%s", strings.Repeat("x", 32<<10))
		log.Debug("later debug")
		log.Error("later error")
		log.Warn("%s", longMessage)
		close(ready)
		<-finish
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	<-ready
	job := app.jobState()
	if job.Pages != 4 {
		t.Fatalf("expected four storage pages, got %d", job.Pages)
	}
	const host = "127.0.0.1:8787"
	handler := app.Handler(host)
	for _, tc := range []struct {
		query string
		want  filteredLogPage
	}{
		{"1?level=problems", filteredLogPage{Text: firstWarning + laterError, Page: 1, Pages: 2}},
		{"2?level=problems", filteredLogPage{Text: longWarning, Page: 2, Pages: 2}},
		{"3?level=problems", filteredLogPage{Text: longWarning, Page: 2, Pages: 2}},
		{"1?level=problems&tail=true", filteredLogPage{Text: longWarning, Page: 2, Pages: 2}},
		{"1?level=error", filteredLogPage{Text: laterError, Page: 1, Pages: 1}},
		{"1?level=debug", filteredLogPage{Text: "[DEBUG] later debug\n", Page: 1, Pages: 1}},
		{"2?level=info", filteredLogPage{Text: strings.Repeat("x", 32<<10) + "\n", Page: 2, Pages: 2}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			w := request(handler, http.MethodGet, "/api/activity/"+job.ID+"/"+tc.query, host, "", "", "")
			var got filteredLogPage
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("page %d of %d with %d bytes, want page %d of %d with %d bytes",
					got.Page, got.Pages, len(got.Text), tc.want.Page, tc.want.Pages, len(tc.want.Text))
			}
		})
	}
}

func TestActivityLogPagesAndFailure(t *testing.T) {
	app := openTest(t, nil)
	entries := map[string]string{}
	for i := range 200 {
		name := fmt.Sprintf("%03d-%s.png", i, strings.Repeat("a", 175))
		entries[name] = "photo"
	}
	if err := app.ImportTakeout(takeoutFixture(t, entries)); err != nil {
		t.Fatal(err)
	}
	waitJob(t, app)
	job := app.jobState()
	if job.Pages < 2 {
		t.Fatalf("expected several pages: %+v", job)
	}
	if err := app.ImportTakeout(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	waitJob(t, app)
	const host = "127.0.0.1:8787"
	handler := app.Handler(host)
	var combined strings.Builder
	for i := 1; i <= job.Pages; i++ {
		w := request(handler, http.MethodGet, fmt.Sprintf("/api/activity/%s/%d", job.ID, i), host, "", "", "")
		var text string
		if err := json.Unmarshal(w.Body.Bytes(), &text); err != nil {
			t.Fatal(err)
		}
		combined.WriteString(text)
	}
	if strings.Count(combined.String(), "extracted ") != len(entries) || !strings.HasSuffix(combined.String(), "completed successfully\n") {
		t.Fatal("incomplete log")
	}
	w := request(handler, http.MethodGet, "/api/activity", host, "", "", "")
	var history []Job
	if err := json.Unmarshal(w.Body.Bytes(), &history); err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || !strings.Contains(history[0].Error, "must contain ZIP") {
		t.Fatalf("failure missing: %+v", history)
	}
	w = request(handler, http.MethodGet, "/api/activity/"+job.ID+"/1?level=problems", host, "", "", "")
	var filtered filteredLogPage
	if err := json.Unmarshal(w.Body.Bytes(), &filtered); err != nil {
		t.Fatal(err)
	}
	if filtered != (filteredLogPage{}) {
		t.Fatalf("expected an empty problems filter for a clean job: %+v", filtered)
	}
	w = request(handler, http.MethodGet, "/api/activity/"+history[0].ID+"/1?level=error", host, "", "", "")
	if err := json.Unmarshal(w.Body.Bytes(), &filtered); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(filtered.Text, "ERROR: [catalog] Import Takeout failed") ||
		strings.Contains(filtered.Text, "Import Takeout started") {
		t.Fatalf("failure missing from error-only log: %+v", filtered)
	}
}

func TestHTTPImportLiveIndexingLog(t *testing.T) {
	for _, tc := range []struct{ name, content, outcome string }{
		{"warnings", "data", "completed with warnings"},
		{"empty media", "", "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := openTest(t, nil)
			settings, err := a.ConfigureSource("Test", takeoutFixture(t, map[string]string{"test.png": tc.content}))
			if err != nil {
				t.Fatal(err)
			}
			const host = "127.0.0.1:8787"
			h := a.Handler(host)
			readLog := func() string {
				w := request(h, "GET", "/api/activity/"+a.jobState().ID+"/1", host, "", "", "")
				var log string
				if err := json.Unmarshal(w.Body.Bytes(), &log); err != nil {
					t.Errorf("log response: %s", w.Body)
				}
				return log
			}
			// Observe the public live tail synchronously before indexing any files.
			var live string
			a.onIndex = func() { live = readLog() }
			body := fmt.Sprintf(`{"sourceId":%q,"mode":"clean"}`, settings.Active)
			w := request(h, "POST", "/api/import", host, "http://"+host, "", body)
			if w.Code != http.StatusAccepted {
				t.Fatal(w.Body)
			}
			waitJob(t, a)
			if !strings.Contains(live, "[google-takeout] Extraction completed with warnings") ||
				!strings.HasSuffix(live, "\n[catalog] Indexing media\n") || strings.Contains(live, "Import completed") || strings.Contains(live, "Import Takeout completed") {
				t.Fatalf("unexpected live log before indexing: %s", live)
			}
			final := readLog()
			_, tail, ok := strings.Cut(final, "[catalog] Cleaning up temporary import files\n")
			if !ok || !strings.Contains(tail, "[catalog] Import Takeout "+tc.outcome) || strings.Count(final, "[catalog] Import Takeout ") != 2 {
				t.Fatalf("unexpected terminal outcome: %s", final)
			}
		})
	}
}

type pausedMigration struct {
	*fakeCloud
	waiting chan struct{}
	resume  chan struct{}
}

func (c *pausedMigration) Ensure(ctx context.Context, asset Asset, file *os.File) error {
	switch asset.Name {
	case "invalid.png":
		return fmt.Errorf("object checksum mismatch")
	case "first.png", "last.png":
		select {
		case c.waiting <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-c.resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.fakeCloud.Ensure(ctx, asset, file)
}

func TestHTTPMigrationProgressBeforeAndAfterCheckpoint(t *testing.T) {
	c := &pausedMigration{fakeCloud: newFake(), waiting: make(chan struct{}), resume: make(chan struct{})}
	app := openTest(t, c)
	names := []string{"first.png", "invalid.png", "last.png"}
	var ids []string
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(app.root.Name(), name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		item, err := app.catalogFile(t.Context(), app.root, name)
		if err != nil {
			t.Fatal(err)
		}
		item.Paths = []string{name}
		if err := app.store.Put(item); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.ID)
	}
	const host = "127.0.0.1:8787"
	handler := app.Handler(host)
	body, err := json.Marshal(map[string][]string{"ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	resp := request(handler, "POST", "/api/migrate", host, "http://"+host, "", string(body))
	if resp.Code != http.StatusAccepted {
		t.Fatal(resp.Body.String())
	}
	read := func(path string, out any) {
		t.Helper()
		w := request(handler, "GET", path, host, "", "", "")
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	finished := make(chan struct{})
	go func() {
		app.wg.Wait()
		close(finished)
	}()
	waitForFile := func() {
		t.Helper()
		select {
		case <-c.waiting:
		case <-finished:
			t.Fatalf("migration exited early: %+v", app.jobState())
		}
	}
	waitForFile()
	var status struct{ Job Job }
	read("/api/status", &status)
	if status.Job.MigratingID != ids[0] || !slices.Equal(status.Job.MigratingIDs, ids) {
		t.Fatalf("expected active and queued items: %+v", status.Job)
	}
	c.resume <- struct{}{}
	waitForFile()
	status.Job = Job{}
	read("/api/status", &status)
	if !slices.Equal(status.Job.MigratingIDs, ids[2:]) {
		t.Fatalf("completed and failed items must leave the queue: %+v", status.Job)
	}
	const live = `[catalog] Migration [3/3] ensuring and verifying cloud object "last.png" · warnings=0 errors=1 successes=1 failures=1 skipped=0`
	const summary = "[catalog] Migration [3/3]"
	const counts = "warnings=0 errors=1 successes=1 failures=1 skipped=0"
	if !status.Job.Running || status.Job.MigratingID != ids[2] || status.Job.Done != 2 || status.Job.Total != 3 || status.Job.CurrentFile != "last.png" || status.Job.FileProgress != summary || status.Job.FileStep != "ensuring and verifying cloud object" || status.Job.BatchCounts != counts {
		t.Fatalf("live job: %+v", status.Job)
	}
	var text string
	path := "/api/activity/" + status.Job.ID + "/1"
	read(path, &text)
	if !strings.Contains(text, live) || strings.Contains(text, `succeeded "last.png"`) {
		t.Fatalf("live activity: %s", text)
	}
	close(c.resume)
	waitJob(t, app)
	read(path, &text)
	status.Job = Job{}
	read("/api/status", &status)
	const totals = "warnings=0 errors=1 successes=2 failures=1 skipped=0"
	if len(status.Job.MigratingIDs) != 0 || status.Job.MigratingID != "" || status.Job.FileProgress != "" || status.Job.CurrentFile != "" || status.Job.FileStep != "" || status.Job.Error == "" || status.Job.Cancelled || status.Job.Detail != "3/3 processed" || status.Job.BatchCounts != totals || !strings.Contains(text, `[3/3] succeeded "last.png" · `+totals) {
		t.Fatalf("final: %+v\n%s", status.Job, text)
	}
}
