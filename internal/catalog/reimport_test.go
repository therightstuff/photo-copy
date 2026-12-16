package catalog

import (
	"archive/zip"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHTTPReimportDatesRepairsLegacyCatalog(t *testing.T) {
	a := openTest(t, nil)
	date := time.Date(2017, 8, 9, 12, 0, 0, 0, time.UTC)
	oldDate := time.Date(2025, 10, 5, 19, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "takeout.zip"))
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	for name, data := range map[string]string{
		"repair.png":          "repair me",
		"bad.png":             "broken JSON",
		"bad.png.json":        "",
		"manual.png":          "legacy manual date",
		"override.png":        "explicit date edit",
		"other.png":           "different source",
		"good.png":            "correct sidecar",
		"good.png.json":       `{"photoTakenTime":{"timestamp":"1600000000"}}`,
		"Folder A/shared.png": "ambiguous date",
		"Folder B/shared.png": "ambiguous date",
		"unused.png":          "not imported",
	} {
		modified := date
		if strings.HasPrefix(name, "Folder B/") {
			modified = date.AddDate(0, 0, 1)
		}
		if !strings.Contains(name, "/") {
			name = "Album/" + name
		}
		w, err := z.CreateHeader(&zip.FileHeader{Name: "Google Photos/" + name, Modified: modified})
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
	settings, err := a.configureSource("Personal export", dir)
	if err != nil {
		t.Fatal(err)
	}
	// Repair must recognize output from the old importer, including renamed files,
	// without requiring a rewritten extraction log.
	for name, data := range map[string]string{
		"Album/repair_1.png":  "repair me",
		"Album/bad.png":       "broken JSON",
		"Album/manual.png":    "legacy manual date",
		"Album/override.png":  "explicit date edit",
		"Album/good.png":      "correct sidecar",
		"Folder A/shared.png": "ambiguous date",
		"other/other.png":     "different source",
	} {
		sourceID := settings.Active
		if strings.HasPrefix(name, "other/") {
			sourceID = "different-source"
		}
		path := filepath.Join(a.root.Name(), "sources", sourceID, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, oldDate, oldDate); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.discover(t.Context()); err != nil {
		t.Fatal(err)
	}

	const host = "127.0.0.1:8787"
	h := a.Handler(host)
	for _, item := range listSortedItems(t, a, "") {
		switch item.Name {
		case "repair_1.png":
			item.Category = "Family"
			item.Tags = []string{"Vacation"}
			item.Migrated = true
			item.Dirty = false
			item.Revision = "cloud-revision"
			item.CloudRevision = "cloud-revision"
		case "manual.png":
			item.Date = oldDate.AddDate(-1, 0, 0)
		case "override.png":
			body := `{"ids":["` + item.ID + `"],"date":"` + oldDate.Format(time.RFC3339) + `"}`
			w := request(h, "POST", "/api/edit", host, "http://"+host, "", body)
			if w.Code != http.StatusOK {
				t.Fatalf("manual edit: %d %s", w.Code, w.Body)
			}
			continue
		default:
			continue
		}
		if err := a.store.Put(item); err != nil {
			t.Fatal(err)
		}
	}

	reimport := func(want string) {
		t.Helper()
		w := request(h, "POST", "/api/reimport", host, "http://"+host, "", "{}")
		if w.Code != http.StatusAccepted {
			t.Fatalf("re-import: %d %s", w.Code, w.Body)
		}
		waitJob(t, a)
		if job := a.jobState(); job.Error != "" || job.Detail != want {
			t.Fatalf("re-import job: %+v, want %q", job, want)
		}
	}
	reimport("2 dates corrected · 1 skipped with conflicting ZIP dates")
	got := listSortedItems(t, a, "")
	if len(got) != 7 {
		t.Fatalf("re-import added or removed media: %d items", len(got))
	}
	for _, item := range got {
		wantDate := oldDate
		switch item.Name {
		case "repair_1.png", "bad.png":
			wantDate = date
		case "manual.png":
			wantDate = oldDate.AddDate(-1, 0, 0)
		}
		if !item.Date.Equal(wantDate) {
			t.Errorf("%s date = %s, want %s", item.Name, item.Date, wantDate)
		}
		if item.Name == "repair_1.png" {
			if !item.Migrated || !item.Dirty || !item.Edited || item.CloudRevision != "cloud-revision" || item.Revision == item.CloudRevision ||
				item.Category != "Family" || len(item.Tags) != 1 || item.Tags[0] != "Vacation" {
				t.Fatalf("re-import lost catalog state: %+v", item)
			}
			info, err := a.root.Stat(item.Paths[0])
			if err != nil {
				t.Fatal(err)
			}
			if !info.ModTime().Equal(oldDate) {
				t.Fatal("re-import changed the media file timestamp")
			}
		}
	}
	reimport("0 dates corrected · 1 skipped with conflicting ZIP dates")
}
