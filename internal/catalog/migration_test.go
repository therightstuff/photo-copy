package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const resumeHost = "127.0.0.1:8787"

func pendingBatches(t *testing.T, app *App) []resumeBatch {
	t.Helper()
	w := request(app.Handler(resumeHost), "GET", "/api/migrations/pending", resumeHost, "", "", "")
	var batches []resumeBatch
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &batches) != nil {
		t.Fatalf("pending migrations: %d %s", w.Code, w.Body)
	}
	return batches
}

func submitMigration(t *testing.T, app *App, ids []string, batch string, want int) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"ids": ids, "resume": batch})
	if err != nil {
		t.Fatal(err)
	}
	w := request(app.Handler(resumeHost), "POST", "/api/migrate", resumeHost, "http://"+resumeHost, "", string(data))
	if w.Code != want {
		t.Fatalf("migrate: %d %s", w.Code, w.Body)
	}
}

func TestHTTPResumeInterruptedMigration(t *testing.T) {
	cloud := &pausedMigration{fakeCloud: newFake(), waiting: make(chan struct{}), resume: make(chan struct{})}
	opts := Options{Workspace: t.TempDir(), Library: "test"}
	app, err := Open(t.Context(), opts, cloud)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, name := range []string{"first.png", "timeout.png", "last.png", "queued.png", "unrelated.png"} {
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
	submitMigration(t, app, ids[:4], "", http.StatusAccepted)
	finished := make(chan struct{})
	go func() {
		app.wg.Wait()
		close(finished)
	}()
	waitForFile := func() {
		t.Helper()
		select {
		case <-cloud.waiting:
		case <-finished:
			t.Fatalf("migration ended early: %+v", app.jobState())
		}
	}
	waitForFile()
	if pending := pendingBatches(t, app); len(pending) > 0 {
		t.Fatalf("offered a running job: %+v", pending)
	}
	cloud.resume <- struct{}{}
	waitForFile()
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	restarted, err := Open(t.Context(), opts, cloud.fakeCloud)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := restarted.Close(); err != nil {
			t.Error(err)
		}
	})
	pending := pendingBatches(t, restarted)
	if len(pending) != 1 || pending[0].ID == "" || len(cloud.records) != 1 {
		t.Fatalf("unexpected queue or automatic uploads: %+v", pending)
	}
	var remaining []string
	for _, item := range pending[0].Items {
		remaining = append(remaining, item.ID)
	}
	if !slices.Equal(remaining, ids[1:4]) {
		t.Fatalf("expected failed, interrupted and queued items, got %v", remaining)
	}
	submitMigration(t, restarted, remaining, pending[0].ID, http.StatusAccepted)
	waitJob(t, restarted)
	if len(cloud.records) != 4 || len(pendingBatches(t, restarted)) != 0 || restarted.jobState().Done != 3 {
		t.Fatalf("resume: %+v", restarted.jobState())
	}
	submitMigration(t, restarted, remaining, pending[0].ID, http.StatusConflict)
}

func TestHTTPResumeRejectsStaleBatch(t *testing.T) {
	cloud := newFake()
	app := openTest(t, cloud)
	item := source(t, app)
	ids := []string{item.ID}
	cloud.saveErr = errors.New("expired credentials")
	submitMigration(t, app, ids, "", http.StatusAccepted)
	waitJob(t, app)
	first := pendingBatches(t, app)[0].ID
	submitMigration(t, app, ids, first, http.StatusAccepted)
	waitJob(t, app)
	second := pendingBatches(t, app)[0].ID
	submitMigration(t, app, ids, first, http.StatusConflict)
	if err := app.Edit(ids, "Revised", nil); err != nil {
		t.Fatal(err)
	}
	submitMigration(t, app, ids, second, http.StatusConflict)
	if len(pendingBatches(t, app)) != 0 {
		t.Fatal("offered edited metadata without a new selection")
	}
	submitMigration(t, app, ids, "", http.StatusAccepted)
	waitJob(t, app)
	onlyBeforeClean := onlyItem(t, app)
	if err := app.store.replaceSourceItems(context.Background(), "test", nil, "clean", nil); err != nil {
		t.Fatal(err)
	}
	if err := app.store.Put(onlyBeforeClean); err != nil {
		t.Fatal(err)
	}
	if len(pendingBatches(t, app)) != 0 {
		t.Fatal("clean import kept a migration")
	}
}
