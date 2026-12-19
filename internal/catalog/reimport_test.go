package catalog

import (
	"archive/zip"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/briandeitte/photo-copy/internal/jpegmeta"
	"github.com/briandeitte/photo-copy/internal/xmp"
)

func TestHTTPReimportDatesRepairsLegacyCatalog(t *testing.T) {
	a := openTest(t, nil)
	date := time.Date(2017, 8, 9, 12, 0, 0, 0, time.UTC)
	rawJPEG := jpegWithCaptureDate(t, "2011:03:04 12:00:00")
	rewrittenJPEG := jpegWithCaptureDate(t, "2011:04:05 12:00:00")
	oldDate := time.Date(2025, 10, 5, 19, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "takeout.zip"))
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	for name, data := range map[string]string{
		"Album/from-year.png":                                       "same photo in album and year",
		"Photos from 2011/from-year.png":                            "same photo in album and year",
		"Photos from 2011/from-year.png.supplemental-metadata.json": `{"photoTakenTime":{"timestamp":"1299456000"}}`,
		"Album/lookalike.png":                                       "album image",
		"Photos from 2011/lookalike.png":                            "other image",
		"Photos from 2011/lookalike.png.json":                       `{"photoTakenTime":{"timestamp":"1299456000"}}`,

		"original.jpg":        string(rawJPEG),
		"rewritten.jpg":       string(rewrittenJPEG),
		"rewritten.jpg.json":  `{"title":"A photo without a capture timestamp"}`,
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
		if name == "original.jpg" {
			modified = time.Time{}
		}
		if name == "rewritten.jpg" || name == "Album/from-year.png" {
			modified = oldDate
		}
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
		"Album/from-year.png": "same photo in album and year",
		"Album/lookalike.png": "album image",
		"Album/original.jpg":  string(rawJPEG),
		"Album/rewritten.jpg": string(rewrittenJPEG),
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
		if name == "Album/rewritten.jpg" {
			if err := jpegmeta.SetMetadata(path, xmp.Metadata{Title: "A photo without a capture timestamp", CreateDate: oldDate}); err != nil {
				t.Fatal(err)
			}
		}
		fileDate := oldDate
		if name == "Album/rewritten.jpg" || name == "Album/from-year.png" {
			// The earlier repair assigned the ZIP time without updating the file.
			fileDate = oldDate.Add(time.Hour)
		}
		if err := os.Chtimes(path, fileDate, fileDate); err != nil {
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
		case "rewritten.jpg", "from-year.png":
			item.Date = oldDate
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
	reimport("7 dates corrected · 1 skipped with conflicting dates")
	got := listSortedItems(t, a, "")
	if len(got) != 11 {
		t.Fatalf("re-import added or removed media: %d items", len(got))
	}
	for _, item := range got {
		wantDate := oldDate
		switch item.Name {
		case "repair_1.png", "bad.png", "lookalike.png":
			wantDate = date
		case "from-year.png":
			wantDate = time.Unix(1299456000, 0)
		case "original.jpg":
			wantDate = time.Date(2011, 3, 4, 12, 0, 0, 0, time.UTC)
		case "rewritten.jpg":
			wantDate = time.Date(2011, 4, 5, 12, 0, 0, 0, time.UTC)
		case "good.png":
			wantDate = time.Unix(1600000000, 0)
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
	reimport("0 dates corrected · 1 skipped with conflicting dates")
}

func jpegWithCaptureDate(t *testing.T, date string) []byte {
	t.Helper()
	// JPEG SOI and APP1, then a little-endian TIFF with DateTimeOriginal in its EXIF IFD.
	header, err := hex.DecodeString("ffd8ffe1004845786966000049492a0008000000010069870400010000001a00000000000000010003900200140000002c00000000000000")
	if err != nil {
		t.Fatal(err)
	}
	return append(append(header, date...), 0, 0xff, 0xd9)
}

func TestHTTPImportUsesJPEGCaptureDateBeforeZIPDate(t *testing.T) {
	a := openTest(t, nil)
	dir := takeoutFixture(t, map[string]string{
		"original.jpg":          string(jpegWithCaptureDate(t, "2011:03:04 12:00:00")),
		"with-sidecar.jpg":      string(jpegWithCaptureDate(t, "2011:04:05 12:00:00")),
		"with-sidecar.jpg.json": `{"photoTakenTime":{"timestamp":"1600000000"}}`,
	})
	if err := a.ImportTakeout(dir); err != nil {
		t.Fatal(err)
	}
	waitJob(t, a)
	got := listSortedItems(t, a, "")
	if len(got) != 2 || got[1].Name != "original.jpg" || !got[1].Date.Equal(time.Date(2011, 3, 4, 12, 0, 0, 0, time.UTC)) ||
		!got[0].Date.Equal(time.Unix(1600000000, 0)) {
		t.Fatalf("unexpected Capture/EXIF ordering: %+v", got)
	}
}

func TestHTTPNumberedSupplementalSidecarAcrossZIPParts(t *testing.T) {
	const album = "Trip album"
	const filename = "[UNSET](554).jpg"
	const sampleJPEG = "\xff\xd8\xff\xd9"
	capture := time.Unix(1310904000, 0).UTC()
	exported := time.Date(2026, 12, 15, 11, 15, 34, 0, time.UTC)
	dir := t.TempDir()
	writePart := func(part, name, contents string) {
		t.Helper()
		f, err := os.Create(filepath.Join(dir, part))
		if err != nil {
			t.Fatal(err)
		}
		z := zip.NewWriter(f)
		entry, err := z.CreateHeader(&zip.FileHeader{
			Name: "Takeout/Google Photos/" + album + "/" + name, Modified: exported,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(contents)); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	writePart("002.zip", filename, sampleJPEG)
	writePart("006.zip", "[UNSET].supplemental-metadata(554).json", `{"title":"[UNSET]","photoTakenTime":{"timestamp":"1310904000"}}`)

	for _, legacy := range []bool{false, true} {
		name := "import"
		if legacy {
			name = "reimport"
		}
		t.Run(name, func(t *testing.T) {
			a := openTest(t, nil)
			settings, err := a.configureSource("Numbered export", dir)
			if err != nil {
				t.Fatal(err)
			}
			if legacy {
				path := filepath.Join("sources", settings.Active, album, filename)
				if err := a.root.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := a.root.WriteFile(path, []byte(sampleJPEG), 0600); err != nil {
					t.Fatal(err)
				}
				if err := a.root.Chtimes(path, exported, exported); err != nil {
					t.Fatal(err)
				}
				if err := a.discover(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			const host = "127.0.0.1:8787"
			w := request(a.Handler(host), "POST", "/api/"+name, host, "http://"+host, "", "{}")
			if w.Code != http.StatusAccepted {
				t.Fatalf("%s: %d %s", name, w.Code, w.Body)
			}
			waitJob(t, a)
			if job := a.jobState(); job.Error != "" {
				t.Fatal(job.Error)
			}
			items := listSortedItems(t, a, "")
			if len(items) != 1 || items[0].Name != filename || !items[0].Date.Equal(capture) {
				t.Fatalf("expected the numbered photo with the date from the second ZIP: %+v", items)
			}
		})
	}
}

func TestHTTPEditedTakeoutCopyUsesOriginalSidecar(t *testing.T) {
	const original = "phone-photo.jpg"
	const edited = "phone-photo-edited.jpg"
	const explicit = "separate-edited.jpg"
	const ambiguous = "duplicate-edited.jpg"
	// Use distinct JPEG comment segments so the two versions never deduplicate.
	jpeg := func(comment string) string {
		return "\xff\xd8\xff\xfe" + string([]byte{0, byte(len(comment) + 2)}) + comment + "\xff\xd9"
	}
	editedBytes := jpeg("edited content")
	dir := takeoutFixture(t, map[string]string{
		original: jpeg("original content"),
		edited:   editedBytes,
		"phone-photo.jpg.supplemental-metadata.json": `{"photoTakenTime":{"timestamp":"1536425466"}}`,
		"separate.jpg":             jpeg("a different original"),
		explicit:                   jpeg("a different edit"),
		"separate.jpg.json":        `{"photoTakenTime":{"timestamp":"1536425466"}}`,
		"separate-edited.jpg.json": `{"photoTakenTime":{"timestamp":"1536511866"}}`,
		"duplicate.jpg":            jpeg("first possible original"),
		ambiguous:                  jpeg("edit with ambiguous original"),
		"duplicate.jpg.json":       `{"photoTakenTime":{"timestamp":"1536425466"}}`,
	})
	duplicatePart := takeoutFixture(t, map[string]string{"duplicate.jpg": jpeg("second possible original")})
	if err := os.Rename(filepath.Join(duplicatePart, "takeout.zip"), filepath.Join(dir, "takeout-2.zip")); err != nil {
		t.Fatal(err)
	}
	wants := map[string]time.Time{
		original: time.Unix(1536425466, 0),
		edited:   time.Unix(1536425466, 0),
		explicit: time.Unix(1536511866, 0),
	}
	for _, endpoint := range []string{"import", "reimport"} {
		t.Run(endpoint, func(t *testing.T) {
			a := openTest(t, nil)
			settings, err := a.configureSource("Edited versions", dir)
			if err != nil {
				t.Fatal(err)
			}
			if endpoint == "reimport" {
				root := filepath.Join("sources", settings.Active)
				if err := a.root.MkdirAll(root, 0700); err != nil {
					t.Fatal(err)
				}
				for filename, data := range map[string]string{
					original: jpeg("original content"), edited: editedBytes,
					explicit: jpeg("a different edit"), ambiguous: jpeg("edit with ambiguous original"),
				} {
					path := filepath.Join(root, filename)
					if err := a.root.WriteFile(path, []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
					old := time.Unix(1797321600, 0)
					if err := a.root.Chtimes(path, old, old); err != nil {
						t.Fatal(err)
					}
				}
				if err := a.discover(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			const host = "127.0.0.1:8787"
			w := request(a.Handler(host), "POST", "/api/"+endpoint, host, "http://"+host, "", "{}")
			if w.Code != http.StatusAccepted {
				t.Fatalf("%s: %d %s", endpoint, w.Code, w.Body)
			}
			waitJob(t, a)
			if job := a.jobState(); job.Error != "" {
				t.Fatal(job.Error)
			}
			seen := make(map[string]bool)
			for _, item := range listSortedItems(t, a, "") {
				if want, ok := wants[item.Name]; ok {
					seen[item.Name] = true
					if !item.Date.Equal(want) {
						t.Errorf("%s has date %s, want %s", item.Name, item.Date, want)
					}
				}
				if item.Name == edited && item.Size != int64(len(editedBytes)) {
					t.Errorf("edited JPEG was rewritten despite inheriting only the date")
				}
				if item.Name == ambiguous {
					seen[ambiguous] = true
					if item.Date.Equal(wants[original]) {
						t.Errorf("copied the sidecar despite ambiguous originals: %s", item.Date)
					}
				}
			}
			if len(seen) != 4 {
				t.Fatalf("missing expected catalog entries: %v", seen)
			}
		})
	}
}

func TestHTTPReimportChecksRewrittenCopyAlongsideExactMatch(t *testing.T) {
	a := openTest(t, nil)
	const name = "photo.jpg"
	const album = "Album"
	original := jpegWithCaptureDate(t, "2010:10:23 23:26:07")
	older := time.Date(2010, 10, 23, 23, 46, 37, 0, time.UTC)
	want := time.Date(2010, 10, 23, 23, 26, 7, 0, time.UTC)
	dir := takeoutFixture(t, map[string]string{
		name: string(original),
	})
	archivePart := t.TempDir()
	archive, err := os.Create(filepath.Join(archivePart, "album.zip"))
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(archive)
	for folder, data := range map[string][]byte{
		album:         original,
		"Other album": jpegWithCaptureDate(t, "2011:03:04 12:00:00"),
	} {
		w, err := z.Create("Google Photos/" + folder + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	if err = archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(archive.Name(), filepath.Join(dir, "album.zip")); err != nil {
		t.Fatal(err)
	}
	settings, err := a.configureSource("Album and timeline", dir)
	if err != nil {
		t.Fatal(err)
	}
	prefix := filepath.Join("sources", settings.Active)
	albumPath := filepath.Join(prefix, album, name)
	exactPath := filepath.Join(prefix, name)
	otherPath := filepath.Join(prefix, "Other album", name)
	for _, path := range []string{exactPath, albumPath, otherPath} {
		if err := a.root.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := a.root.WriteFile(path, original, 0600); err != nil {
			t.Fatal(err)
		}
		if path != exactPath {
			if err := jpegmeta.SetMetadataInRoot(a.root, path, xmp.Metadata{Title: path, CreateDate: older}); err != nil {
				t.Fatal(err)
			}
		}
		stamp := older
		if path == exactPath {
			stamp = want
		}
		if err := a.root.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.discover(t.Context()); err != nil {
		t.Fatal(err)
	}
	const host = "127.0.0.1:8787"
	resp := request(a.Handler(host), "POST", "/api/reimport", host, "http://"+host, "", "{}")
	if resp.Code != http.StatusAccepted {
		t.Fatalf("reimport: %d %s", resp.Code, resp.Body)
	}
	waitJob(t, a)
	items := listSortedItems(t, a, "")
	if len(items) != 3 {
		t.Fatalf("expected 3 records, got %d", len(items))
	}
	for _, item := range items {
		stamp := want
		if item.Paths[0] == otherPath {
			stamp = older
		}
		if !item.Date.Equal(stamp) {
			t.Errorf("%s: date = %s, want %s", item.Paths[0], item.Date, stamp)
		}
	}
}

func TestHTTPGooglePhotoDateOverridesCameraDates(t *testing.T) {
	const host = "127.0.0.1:8787"
	const day = "?after=1980-12-08&before=1980-12-08"
	const sidecar = `{"photoTakenTime":{"timestamp":"345124800"},"creationTime":{"timestamp":"1600000000"}}`
	const name = "IMG_20150506_070809.jpg"
	a := openTest(t, nil)
	dir := takeoutFixture(t, map[string]string{
		name:                                 string(jpegWithCaptureDate(t, "2011:04:05 12:00:00")),
		name + ".supplemental-metadata.json": sidecar,
		"manual.jpg":                         string(jpegWithCaptureDate(t, "2013:04:05 12:00:00")),
		"manual.jpg.json":                    sidecar,
		"IMG_20070203_040506.png":            "scan",
		"IMG_20070203_040506.png.json":       sidecar,
	})
	settings, err := a.ConfigureSource("Scans", dir)
	if err != nil {
		t.Fatal(err)
	}
	post := func(route, body string) {
		t.Helper()
		w := request(a.Handler(host), "POST", "/api/"+route, host, "http://"+host, "", body)
		if w.Code != http.StatusAccepted {
			t.Fatal(w.Body)
		}
		waitJob(t, a)
		if job := a.jobState(); job.Error != "" {
			t.Fatal(job.Error)
		}
	}
	source := `{"sourceId":"` + settings.Active + `"`
	post("import", source+`,"mode":"clean"}`)
	items := listSortedItems(t, a, day+"&status=google-dates")
	if len(items) != 3 {
		t.Fatalf("expected three December 8 photos, got %+v", items)
	}
	old := time.Date(2011, 4, 5, 12, 0, 0, 0, time.UTC)
	for _, item := range items {
		switch item.Name {
		case "manual.jpg":
			if err := a.edit(metadataEdit{IDs: []string{item.ID}, Date: &old}); err != nil {
				t.Fatal(err)
			}
		case name:
			// Simulate an older import that chose EXIF over the sidecar.
			item.Date = old
			if err := a.root.Chtimes(item.Paths[0], old, old); err != nil {
				t.Fatal(err)
			}
			if err := a.store.Put(item); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, count := range []string{"1", "0"} {
		post("recover-missing", source+`,"googleOnly":true}`)
		if !strings.HasPrefix(a.jobState().Detail, count+" dates corrected") {
			t.Fatal(a.jobState())
		}
		got := listSortedItems(t, a, day+"&status=google-dates&q=IMG_20150506")
		if len(got) != 1 || got[0].Name != name || !got[0].Date.Equal(time.Unix(345124800, 0)) {
			t.Fatalf("unexpected corrections: %+v", got)
		}
		info, err := a.root.Stat(got[0].Paths[0])
		if err != nil || !info.ModTime().Equal(old) {
			t.Fatalf("media changed: %v %v", info, err)
		}
		if len(listSortedItems(t, a, day)) != 2 {
			t.Fatal("manual date overwritten")
		}
	}
}
