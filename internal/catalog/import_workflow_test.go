package catalog

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHTTPWorkspaceImportChoices(t *testing.T) {
	a := openTest(t, nil)
	const host = "127.0.0.1:8787"
	h := a.Handler(host)
	post := func(route, body string) {
		t.Helper()
		w := request(h, "POST", "/api/import"+route, host, "http://"+host, "", body)
		if w.Code != http.StatusAccepted {
			t.Fatalf("%s: %d %s", route, w.Code, w.Body)
		}
	}
	start := func(id, mode string) { post("", fmt.Sprintf(`{"sourceId":%q,"mode":%q}`, id, mode)) }
	finish := func() {
		t.Helper()
		waitJob(t, a)
		if job := a.jobState(); job.Error != "" {
			t.Fatal(job.Error)
		}
	}
	source := func(name string, files map[string]string) string {
		settings, err := a.ConfigureSource(name, takeoutFixture(t, files))
		if err != nil {
			t.Fatal(err)
		}
		return settings.Active
	}
	old := source("First", map[string]string{"a.png": "old", "b.png": "keep", "c.png": "same"})
	start(old, "")
	finish()
	next := source("Second", map[string]string{"a.png": "new", "d.png": "same"})
	w := request(h, "GET", "/api/import/plan", host, "", "", "")
	var plan importPlan
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil || !plan.Replace {
		t.Fatalf("other source missed: %s", w.Body)
	}
	ready := make(chan struct{}, 1)
	a.onDuplicate = func() { ready <- struct{}{} }
	answer := func(choice string) {
		t.Helper()
		<-ready
		w := request(h, "GET", "/api/status", host, "", "", "")
		var status struct{ Job Job }
		if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil || status.Job.Duplicate == nil {
			t.Fatalf("no duplicate prompt: %s", w.Body)
		}
		page := request(h, "GET", "/api/activity/"+status.Job.ID+"/1", host, "", "", "")
		var log string
		if err := json.Unmarshal(page.Body.Bytes(), &log); err != nil {
			t.Fatal(err)
		}
		if !status.Job.Running || strings.Contains(log, "Import completed") || strings.Contains(log, "Import Takeout completed") {
			t.Fatalf("premature completion while waiting for a choice: %s", log)
		}
		for _, phase := range []string{"Extraction completed with warnings", "Indexing media", "Preparing date matches", "Checking capture dates", "Applying capture dates", "Updating workspace"} {
			_, rest, found := strings.Cut(log, phase)
			if !found {
				t.Fatalf("missing live phase %q in %s", phase, log)
			}
			log = rest
		}
		post("/choice", fmt.Sprintf(`{"id":%q,"choice":%q}`, status.Job.Duplicate.ID, choice))
	}
	check := func(id, name, content string) {
		t.Helper()
		data, err := a.root.ReadFile(filepath.Join("sources", id, name))
		if content == "" && errors.Is(err, os.ErrNotExist) {
			return
		}
		if err != nil || string(data) != content {
			t.Fatalf("%s: %s %v", name, data, err)
		}
	}
	start(next, "combine")
	answer("replace")
	answer("cancel")
	waitJob(t, a)
	if !a.jobState().Cancelled {
		t.Fatal("not cancelled")
	}
	check(old, "a.png", "old")
	check(next, "a.png", "")
	start(next, "combine")
	answer("replace")
	answer("rename")
	finish()
	check(old, "a.png", "")
	check(old, "b.png", "keep")
	check(old, "c.png", "same")
	check(next, "a.png", "new")
	check(next, "d_1.png", "same")
	start(next, "clean")
	finish()
	check(old, "b.png", "")
	check(old, "c.png", "")
	check(next, "d_1.png", "")
	check(next, "d.png", "same")
	count := 0
	if err := a.store.Each(func(item Item) error {
		count++
		if len(item.Paths) != 1 || !sourceMatches(item, next) {
			t.Errorf("stale item %+v", item)
		}
		return nil
	}); err != nil || count != 2 {
		t.Fatalf("%d items: %v", count, err)
	}
	dir := takeoutFixture(t, map[string]string{"repeat.png": "one"})
	part := takeoutFixture(t, map[string]string{"repeat.png": "two"})
	if err := os.Rename(filepath.Join(part, "takeout.zip"), filepath.Join(dir, "takeout-2.zip")); err != nil {
		t.Fatal(err)
	}
	settings, err := a.ConfigureSource("Multiple parts", dir)
	if err != nil {
		t.Fatal(err)
	}
	start(settings.Active, "combine")
	answer("rename")
	finish()
	for _, name := range []string{"repeat.png", "repeat_1.png"} {
		if _, err := a.root.Stat(filepath.Join("sources", settings.Active, name)); err != nil {
			t.Fatal(err)
		}
	}

}

func TestHTTPImportTimestampFallbacks(t *testing.T) {
	a := openTest(t, nil)
	movie := make([]byte, 116)
	binary.BigEndian.PutUint32(movie, 116)
	copy(movie[4:], "moov")
	binary.BigEndian.PutUint32(movie[8:], 108)
	copy(movie[12:], "mvhd")
	binary.BigEndian.PutUint32(movie[20:], 2082844800+1400000000)
	dir := takeoutFixture(t, map[string]string{
		"VID_20240101_000000.mp4": string(movie),
		"IMG_20120501_121314.png": "camera",
		"upload.heic":             "upload",
		"upload.heic.json":        `{"creationTime":{"timestamp":"1500000000"}}`,
	})
	settings, err := a.ConfigureSource("Dates", dir)
	if err != nil {
		t.Fatal(err)
	}
	const host = "127.0.0.1:8787"
	w := request(a.Handler(host), "POST", "/api/import", host, "http://"+host, "", fmt.Sprintf(`{"sourceId":%q}`, settings.Active))
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Body)
	}
	waitJob(t, a)
	expected := map[string]time.Time{
		"VID_20240101_000000.mp4": time.Unix(1400000000, 0),
		"IMG_20120501_121314.png": time.Date(2012, 5, 1, 12, 13, 14, 0, time.UTC),
		"upload.heic":             time.Unix(1500000000, 0),
	}
	if err := a.store.Each(func(item Item) error {
		info, err := a.root.Stat(item.Paths[0])
		if err != nil {
			return err
		}
		if !item.Date.Equal(expected[item.Name]) || !info.ModTime().Equal(item.Date) {
			t.Errorf("%s catalog %v file %v", item.Name, item.Date, info.ModTime())
		}
		delete(expected, item.Name)
		return nil
	}); err != nil || len(expected) != 0 || a.jobState().Warnings != 1 {
		t.Fatalf("%v missing %v job %+v", err, expected, a.jobState())
	}
}

func TestCleanImportGalleryBeforeCommit(t *testing.T) {
	a := openTest(t, nil)
	old := readySource(t, a)
	settings, err := a.ConfigureSource("Next", takeoutFixture(t, map[string]string{"next.png": "new bytes"}))
	if err != nil {
		t.Fatal(err)
	}
	const host = "127.0.0.1:8787"
	h := a.Handler(host)
	var observed bool
	a.onIndex = func() {
		observed = true
		w := request(h, "GET", "/api/items", host, "", "", "")
		var page struct {
			CleanImport bool
			Total       int
			Items       []Item
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || !page.CleanImport || page.Total != 1 || len(page.Items) != 1 || page.Items[0].Name != "next.png" {
			t.Errorf("live gallery: %s", w.Body)
			return
		}
		media := request(h, "GET", "/api/media/"+page.Items[0].ID, host, "", "", "")
		if media.Code != 200 || media.Body.String() != "new bytes" {
			t.Errorf("live preview: %d %s", media.Code, media.Body)
		}
		if _, err := a.store.Get(old.ID); err != nil {
			t.Errorf("original removed prematurely: %v", err)
		}
	}
	w := request(h, "POST", "/api/import", host, "http://"+host, "", fmt.Sprintf(`{"sourceId":%q,"mode":"clean"}`, settings.Active))
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Body)
	}
	waitJob(t, a)
	if !observed || a.jobState().Error != "" || onlyItem(t, a).Name != "next.png" {
		t.Fatalf("import: %+v", a.jobState())
	}
}

func TestHTTPImportCountsRepeatedFilesOnceAcrossFilters(t *testing.T) {
	a := openTest(t, nil)
	dir := takeoutFixture(t, map[string]string{"first.png": "same", "second.png": "same", "third.png": "same", "fourth.png": "different"})
	settings, err := a.ConfigureSource("Copies", dir)
	if err != nil {
		t.Fatal(err)
	}
	const host = "127.0.0.1:8787"
	h := a.Handler(host)
	w := request(h, "POST", "/api/import", host, "http://"+host, "", fmt.Sprintf(`{"sourceId":%q,"mode":"clean"}`, settings.Active))
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Body)
	}
	waitJob(t, a)
	if job := a.jobState(); job.Error != "" || !strings.Contains(job.Detail, "4 extracted · 2 unique in export · 2 extra copies") {
		t.Fatalf("unexpected import counts: %+v", job)
	}
	for query, want := range map[string]int{"": 2, "?source=other": 0, "?status=trash": 0, "?q=first": 1} {
		w := request(h, "GET", "/api/items"+query, host, "", "", "")
		var page struct{ WorkspaceTotal, Matched int }
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || page.WorkspaceTotal != 2 || page.Matched != want {
			t.Fatalf("query %q: %s", query, w.Body)
		}
	}
}

func TestDuplicateHashesSurviveRestart(t *testing.T) {
	for _, mode := range []string{"web", "resumable", "older workspace"} {
		t.Run(mode, func(t *testing.T) {
			opts := Options{Workspace: t.TempDir(), Library: "test"}
			open := func() *App {
				t.Helper()
				a, err := Open(t.Context(), opts, nil)
				if err != nil {
					t.Fatal(err)
				}
				return a
			}
			a := open()
			const host = "127.0.0.1:8787"
			// The two PNGs have different text chunks and the same image data.
			files := map[string]string{}
			for _, name := range []string{"a", "b"} {
				files[name+".png"] = "\x89PNG\r\n\x1a\n\x00\x00\x00\x01tEXt" + name + "aaaa\x00\x00\x00\x01IDAT@bbbb"
			}
			switch mode {
			case "web":
				settings, err := a.ConfigureSource("Photos", takeoutFixture(t, files))
				if err != nil {
					t.Fatal(err)
				}
				w := request(a.Handler(host), "POST", "/api/import", host, "http://"+host, "", fmt.Sprintf(`{"sourceId":%q}`, settings.Active))
				if w.Code != http.StatusAccepted {
					t.Fatal(w.Body.String())
				}
			case "resumable":
				if err := a.ImportTakeout(takeoutFixture(t, files)); err != nil {
					t.Fatal(err)
				}
			case "older workspace":
				for name, data := range files {
					if err := a.root.WriteFile(name, []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
					item := Item{Asset: Asset{ID: fmt.Sprintf("%x", sha256.Sum256([]byte(data))), Name: name, Size: int64(len(data))}, Paths: []string{name}}
					if err := a.store.Put(item); err != nil {
						t.Fatal(err)
					}
				}
				if got := listSortedItems(t, a, "?status=duplicates"); len(got) != 2 {
					t.Fatalf("initial scan found %d cards", len(got))
				}
			}
			waitJob(t, a)
			if job := a.jobState(); job.Error != "" {
				t.Fatal(job.Error)
			}
			if err := a.Close(); err != nil {
				t.Fatal(err)
			}
			// No scan before restart in either import case. Without a durable
			// cache the gallery cannot match the files after they go offline.
			if err := os.Rename(filepath.Join(opts.Workspace, "media"), filepath.Join(opts.Workspace, "offline")); err != nil {
				t.Fatal(err)
			}
			reopened := open()
			t.Cleanup(func() {
				if err := reopened.Close(); err != nil {
					t.Error(err)
				}
			})
			if got := listSortedItems(t, reopened, "?status=duplicates"); len(got) != 2 {
				t.Fatalf("after restart found %d cards, want 2", len(got))
			}
		})
	}
}

func TestHTTPCombineAppliesGoogleDates(t *testing.T) {
	const host = "127.0.0.1:8787"
	a := openTest(t, nil)
	h := a.Handler(host)
	post := func(route, body string) {
		t.Helper()
		w := request(h, "POST", "/api/import"+route, host, "http://"+host, "", body)
		if w.Code != http.StatusAccepted {
			t.Fatal(w.Body)
		}
	}
	start := func(mode string, files map[string]string) {
		t.Helper()
		settings, err := a.ConfigureSource(mode, takeoutFixture(t, files))
		if err != nil {
			t.Fatal(err)
		}
		post("", fmt.Sprintf(`{"sourceId":%q,"mode":%q}`, settings.Active, mode))
	}
	const name = "IMG_20150506_070809.png"
	start("clean", map[string]string{name: "scan"})
	waitJob(t, a)
	original := onlyItem(t, a)
	if original.Date.Year() != 2015 {
		t.Fatal(original.Date)
	}
	prompt := make(chan struct{}, 1)
	a.onDuplicate = func() { prompt <- struct{}{} }
	start("combine", map[string]string{name: "scan", name + ".json": `{"photoTakenTime":{"timestamp":"345124800"},"creationTime":{"timestamp":"1600000000"}}`})
	<-prompt
	post("/choice", fmt.Sprintf(`{"id":%q,"choice":"rename"}`, a.jobState().Duplicate.ID))
	waitJob(t, a)
	if err := a.jobState().Error; err != "" {
		t.Fatal(err)
	}
	got := listSortedItems(t, a, "?status=google-dates&after=1980-12-08&before=1980-12-08")
	if len(got) != 1 || got[0].ID != original.ID || len(got[0].Paths) != 2 {
		t.Fatalf("expected one updated record for both copies: %+v", got)
	}
}
