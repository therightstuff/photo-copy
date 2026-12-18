package catalog

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func takeoutFixture(t *testing.T, entries map[string]string) string {
	t.Helper()
	return albumFixture(t, "Photos from 2024", entries)
}

func albumFixture(t *testing.T, album string, entries map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "takeout.zip"))
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	for name, content := range entries {
		w, e := z.Create("Takeout/Google Photos/" + album + "/" + name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = w.Write([]byte(content)); e != nil {
			t.Fatal(e)
		}
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestHTTPSourcesSwitchIsolationDeduplicationAndRestart(t *testing.T) {
	workspace := t.TempDir()
	cloud := newFake()
	opts := Options{Workspace: workspace, Library: "test"}
	app, err := Open(context.Background(), opts, cloud)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if app != nil {
			_ = app.Close()
		}
	}()
	host := "127.0.0.1:8787"
	handler := app.Handler(host)
	call := func(method, path string, body any) []byte {
		t.Helper()
		data, e := json.Marshal(body)
		if e != nil {
			t.Fatal(e)
		}
		w := request(handler, method, path, host, "http://"+host, "secret", string(data))
		if w.Code >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	configure := func(name, path string) string {
		t.Helper()
		var settings SourceSettings
		if e := json.Unmarshal(call("POST", "/api/sources", map[string]string{"name": name, "path": path}), &settings); e != nil {
			t.Fatal(e)
		}
		return settings.Active
	}
	importSelected := func() {
		t.Helper()
		call("POST", "/api/import", map[string]string{})
		waitJob(t, app)
		if job := app.jobState(); job.Error != "" {
			t.Fatal(job.Error)
		}
	}
	firstDir := takeoutFixture(t, map[string]string{"photo.png": "account one", "shared.png": "shared media"})
	secondDir := takeoutFixture(t, map[string]string{"photo.png": "account two", "shared.png": "shared media"})
	first := configure("Personal", firstDir)
	var count int
	if e := app.store.Each(func(Item) error { count++; return nil }); e != nil || count != 0 {
		t.Fatal("configuration must not import", e)
	}
	importSelected()
	ids := []string{}
	if e := app.store.Each(func(i Item) error { ids = append(ids, i.ID); return nil }); e != nil {
		t.Fatal(e)
	}
	if err = app.Edit(ids, "Family", []string{"remembered"}); err != nil {
		t.Fatal(err)
	}
	if err = app.Migrate(ids); err != nil {
		t.Fatal(err)
	}
	waitJob(t, app)
	if app.jobState().Error != "" {
		t.Fatal(app.jobState().Error)
	}
	second := configure("Work", secondDir)
	if second == first {
		t.Fatal("sources share extraction identity")
	}
	importSelected()
	// Repeating an import uses that source's log without skipping another account's same-named photo.
	importSelected()
	count = 0
	shared := false
	if err = app.store.Each(func(i Item) error {
		count++
		if i.Name == "shared.png" {
			shared = true
			if !i.Migrated || i.Category != "Family" || len(i.Tags) != 1 || len(i.Paths) != 2 || !sourceMatches(i, first) || !sourceMatches(i, second) {
				t.Fatalf("shared media lost state: %+v", i)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != 3 || !shared {
		t.Fatalf("want three unique assets, got %d", count)
	}
	for _, id := range []string{first, second} {
		var result struct {
			WorkspaceTotal int    `json:"workspaceTotal"`
			Items          []Item `json:"items"`
			Total          int    `json:"total"`
		}
		if err = json.Unmarshal(call("GET", "/api/items?source="+id, nil), &result); err != nil {
			t.Fatal(err)
		}
		if result.WorkspaceTotal != 3 || result.Total != 2 || len(result.Items) != 2 {
			t.Fatalf("source filter: %+v", result)
		}
	}
	call("POST", "/api/sources/select", map[string]string{"id": first})
	renamed := configure("Personal archive", firstDir)
	if renamed != first {
		t.Fatal("renaming changed source ID")
	}
	if err = app.Close(); err != nil {
		t.Fatal(err)
	}
	app = nil
	reopened, err := Open(context.Background(), opts, cloud)
	if err != nil {
		t.Fatal(err)
	}
	app = reopened
	settings, err := app.store.Sources()
	if err != nil || settings.Active != first || len(settings.Sources) != 2 || settings.Sources[0].Name != "Personal archive" {
		t.Fatalf("restart lost sources: %+v %v", settings, err)
	}
}

func TestSourceValidationLocalAccessAndBusy(t *testing.T) {
	app := openTest(t, nil)
	dir := takeoutFixture(t, map[string]string{"photo.png": "photo"})
	host := "127.0.0.1:8787"
	handler := app.Handler(host)
	for _, tc := range []struct {
		method, path, origin, token, body string
		code                              int
	}{
		{"GET", "/api/sources", "", "", "", http.StatusOK},
		{"POST", "/api/sources", "https://attacker.example", "secret", `{}`, http.StatusForbidden},
		{"POST", "/api/sources/select", "http://" + host, "secret", `{"id":"unknown"}`, http.StatusConflict},
	} {
		w := request(handler, tc.method, tc.path, host, tc.origin, tc.token, tc.body)
		if w.Code != tc.code {
			t.Fatalf("%s: %d %s", tc.path, w.Code, w.Body.String())
		}
	}
	for _, tc := range []struct{ name, path string }{{"", dir}, {"Empty", t.TempDir()}, {"Workspace", app.opts.Workspace}, {"Missing", filepath.Join(dir, "missing")}} {
		if _, err := app.ConfigureSource(tc.name, tc.path); err == nil {
			t.Fatalf("accepted invalid source: %+v", tc)
		}
	}
	settings, err := app.ConfigureSource("Personal", dir)
	if err != nil {
		t.Fatal(err)
	}
	app.gate.Lock()
	if _, err = app.SelectSource(settings.Active); err == nil || !strings.Contains(err.Error(), "another operation") {
		t.Fatal("selection changed during a job", err)
	}
	if _, err = app.ConfigureSource("Other", dir); err == nil {
		t.Fatal("configuration changed during a job")
	}
	app.gate.Unlock()
	if err = os.Rename(dir, dir+"-unmounted"); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Rename(dir+"-unmounted", dir) }()
	if _, err = app.SelectSource(settings.Active); err != nil {
		t.Fatal("unmounted source cannot be selected", err)
	}
	if err = app.ImportSource(); err != nil {
		t.Fatal(err)
	}
	waitJob(t, app)
	if app.jobState().Error == "" {
		t.Fatal("missing source was silently accepted")
	}
}

func TestLegacyImportGainsSourceWithoutLosingMigrationState(t *testing.T) {
	app := openTest(t, newFake())
	original := source(t, app)
	if err := app.Edit([]string{original.ID}, "Archive", []string{"kept"}); err != nil {
		t.Fatal(err)
	}
	if err := app.Migrate([]string{original.ID}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, app)
	if app.jobState().Error != "" {
		t.Fatal(app.jobState().Error)
	}
	dir := takeoutFixture(t, map[string]string{"photo.png": "synthetic media"})
	settings, err := app.ConfigureSource("Original account", dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = app.ImportSource(); err != nil {
		t.Fatal(err)
	}
	waitJob(t, app)
	if app.jobState().Error != "" {
		t.Fatal(app.jobState().Error)
	}
	item := onlyItem(t, app)
	if item.ID != original.ID || !item.Migrated || item.Category != "Archive" || len(item.Tags) != 1 || len(item.Paths) != 2 || !sourceMatches(item, settings.Active) {
		t.Fatalf("legacy state lost: %+v", item)
	}
}

func TestHTTPImportRecoversDatesAndReplacesOnlyConfirmedSource(t *testing.T) {
	a := openTest(t, nil)
	dir := t.TempDir()
	archive := filepath.Join(dir, "takeout.zip")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	for name, data := range map[string]string{
		"Album/photo.png":                 "identical image",
		"Photos from 2010/photo.png":      "identical image",
		"Photos from 2010/photo.png.json": `{"photoTakenTime":{"timestamp":"1287876367"}}`,
	} {
		w, err := z.Create("Google Photos/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	archiveBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := a.ConfigureSource("Album", dir)
	if err != nil {
		t.Fatal(err)
	}

	const host = "127.0.0.1:8787"
	h := a.Handler(host)
	plan := func(replace bool) {
		t.Helper()
		w := request(h, "GET", "/api/import/plan", host, "", "", "")
		var got importPlan
		if w.Code != http.StatusOK {
			t.Fatalf("plan: %d %s", w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.SourceID != settings.Active || got.Replace != replace {
			t.Fatalf("plan = %+v, want selected source and replace=%t", got, replace)
		}
	}
	importAndWait := func(sourceID string, replace bool) Job {
		t.Helper()
		body, err := json.Marshal(map[string]any{"sourceId": sourceID, "replace": replace})
		if err != nil {
			t.Fatal(err)
		}
		w := request(h, "POST", "/api/import", host, "http://"+host, "", string(body))
		if w.Code != http.StatusAccepted {
			t.Fatalf("import: %d %s", w.Code, w.Body)
		}
		waitJob(t, a)
		return a.jobState()
	}
	plan(false)
	if job := importAndWait(settings.Active, false); job.Error != "" || !strings.Contains(job.Detail, "1 dates corrected") {
		t.Fatalf("clean import did not include date recovery: %+v", job)
	}
	item := onlyItem(t, a)
	want := time.Unix(1287876367, 0)
	if !item.Date.Equal(want) {
		t.Fatalf("single import date = %s, want %s", item.Date, want)
	}
	if info, err := a.root.Stat(item.Paths[0]); err != nil || !info.ModTime().Equal(want) {
		t.Fatalf("recovered file time: %v, %v", info, err)
	}
	if err := a.Edit([]string{item.ID}, "Keep", []string{"memory"}); err != nil {
		t.Fatal(err)
	}
	obsolete := filepath.Join("sources", settings.Active, "obsolete.png")
	other := filepath.Join("sources", "other-source", "other.png")
	for _, path := range []string{obsolete, other} {
		if err := a.root.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := a.root.WriteFile(path, []byte(path), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.discover(t.Context()); err != nil {
		t.Fatal(err)
	}
	plan(true)
	assertOldFile := func() {
		t.Helper()
		if _, err := a.root.Stat(obsolete); err != nil {
			t.Fatalf("lost previous media: %v", err)
		}
	}
	if job := importAndWait(settings.Active, false); !strings.Contains(job.Error, "confirm") {
		t.Fatalf("replacement without confirmation: %+v", job)
	}
	assertOldFile()
	if job := importAndWait("another-source", true); !strings.Contains(job.Error, "source changed") {
		t.Fatalf("replacement accepted a stale source: %+v", job)
	}
	assertOldFile()
	if err := os.WriteFile(archive, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if job := importAndWait(settings.Active, true); job.Error == "" {
		t.Fatalf("invalid archive replaced good media: %+v", job)
	}
	assertOldFile()
	if err := os.WriteFile(archive, archiveBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if job := importAndWait(settings.Active, true); job.Error != "" {
		t.Fatalf("confirmed import failed: %+v", job)
	}
	if _, err := a.root.Stat(obsolete); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("obsolete media remains after confirmation: %v", err)
	}
	if _, err := a.root.Stat(other); err != nil {
		t.Fatalf("other source was affected: %v", err)
	}
	items := listSortedItems(t, a, "")
	if len(items) != 2 {
		t.Fatalf("expected refreshed photo and other source, got %d records", len(items))
	}
	refreshed, err := a.store.Get(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !refreshed.Date.Equal(want) || refreshed.Category != "Keep" || !slices.Equal(refreshed.Tags, []string{"memory"}) {
		t.Fatalf("replacement did not retain date or labels: %+v", refreshed)
	}
	manual := time.Date(2009, 4, 5, 11, 30, 0, 0, time.UTC)
	body, err := json.Marshal(metadataEdit{IDs: []string{item.ID}, Date: &manual})
	if err != nil {
		t.Fatal(err)
	}
	w := request(h, "POST", "/api/edit", host, "http://"+host, "", string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", w.Code, w.Body)
	}
	if job := importAndWait(settings.Active, true); job.Error != "" {
		t.Fatalf("replacement after manual edit failed: %+v", job)
	}
	got, err := a.store.Get(item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Date.Equal(manual) || !got.DateEdited {
		t.Fatalf("new import overwrote a manual date: %+v", got)
	}
}
