package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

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
}
