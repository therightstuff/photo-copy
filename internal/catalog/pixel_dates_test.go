package catalog

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHTTPRecoverPlaceholderJPEG(t *testing.T) {
	// Different quantization tables encode this flat image with identical pixels.
	photo := func(level byte, quality int) string {
		im := image.NewYCbCr(image.Rect(0, 0, 19, 17), image.YCbCrSubsampleRatio420)
		for i := range im.Y {
			im.Y[i] = level
		}
		for i := range im.Cb {
			im.Cb[i], im.Cr[i] = 128, 128
		}
		var b bytes.Buffer
		if err := jpeg.Encode(&b, im, &jpeg.Options{Quality: quality}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	placeholder, original := photo(128, 60), photo(128, 90)
	testPixelDates(t, placeholder, original, photo(20, 90))
}

func testPixelDates(t *testing.T, placeholder, original, different string) {
	for _, mode := range []string{"clean", "repair", "conflict", "different"} {
		t.Run(mode, func(t *testing.T) {
			a := openTest(t, nil)
			dir := albumFixture(t, "third snow (2011)", map[string]string{"[UNSET].jpg": placeholder})
			settings, err := a.ConfigureSource("Dates", dir)
			if err != nil {
				t.Fatal(err)
			}
			const host = "127.0.0.1:8787"
			h := a.Handler(host)
			post := func(route string) {
				t.Helper()
				body := fmt.Sprintf(`{"sourceId":%q}`, settings.Active)
				if route == "import" && mode == "clean" {
					body = fmt.Sprintf(`{"sourceId":%q,"mode":"clean"}`, settings.Active)
				}
				w := request(h, "POST", "/api/"+route, host, "http://"+host, "", body)
				if w.Code != http.StatusAccepted {
					t.Fatal(w.Body)
				}
				waitJob(t, a)
				if job := a.jobState(); job.Error != "" {
					t.Fatal(job.Error)
				}
			}
			if mode == "repair" {
				post("import")
				if len(onlyItem(t, a).Warnings) != 1 {
					t.Fatal("missing fallback warning")
				}
			}
			entries := map[string]string{"dated(155).jpg": original, "dated.jpg.supplemental-metadata(155).json": `{"photoTakenTime":{"timestamp":"1287876367"}}`}
			if mode == "conflict" {
				entries["copy.jpg"] = original
				entries["copy.jpg.json"] = `{"photoTakenTime":{"timestamp":"1287876368"}}`
			}
			if mode == "different" {
				entries["dated(155).jpg"] = different
			}
			part := takeoutFixture(t, entries)
			if err := os.Rename(filepath.Join(part, "takeout.zip"), filepath.Join(dir, "takeout-2.zip")); err != nil {
				t.Fatal(err)
			}
			if mode == "repair" {
				post("recover-missing")
				job := a.jobState()
				if job.Total != 1 || job.Done != 1 || job.LastProgress == 0 {
					t.Fatalf("expected one date match, independent of archive count: %+v", job)
				}
				w := request(h, "GET", "/api/activity/"+job.ID+"/1", host, "", "", "")
				if !strings.Contains(w.Body.String(), "Applying capture dates: 1/1 matches checked, corrections: 1") || !strings.Contains(w.Body.String(), "Update photo dates completed successfully") {
					t.Fatalf("missing repair progress or outcome: %s", w.Body)
				}
			} else {
				post("import")
			}
			want := time.Unix(1287876367, 0)
			found := false
			if err := a.store.Each(func(item Item) error {
				if item.Name != "[UNSET].jpg" {
					return nil
				}
				found = true
				if item.Title != "third snow (2011)/[UNSET].jpg" {
					t.Errorf("unexpected imported title %q", item.Title)
				}
				info, err := a.root.Stat(item.Paths[0])
				if err != nil {
					return err
				}
				if !info.ModTime().Equal(item.Date) {
					t.Errorf("file %v catalog %v", info.ModTime(), item.Date)
				}
				if mode == "different" || mode == "conflict" {
					if item.Date.Equal(want) || len(item.Warnings) == 0 {
						t.Errorf("unjustified date %+v", item)
					}
				} else if !item.Date.Equal(want) || len(item.Warnings) != 0 {
					t.Errorf("unrepaired %+v", item)
				}
				return nil
			}); err != nil || !found {
				t.Fatalf("missing placeholder: %v", err)
			}
			job := a.jobState()
			if mode == "clean" && (job.Warnings != 0 || !strings.Contains(job.Detail, "Unverified dates: 0")) {
				t.Fatalf("clean import retained provisional warnings after recovery: %+v", job)
			}
			if (mode == "different" || mode == "conflict") && !strings.Contains(job.Detail, "Unverified dates: 1") {
				t.Fatalf("clean import hid unresolved dates: %+v", job)
			}
			w := request(h, "POST", "/api/activity/"+job.ID+"/dismiss", host, "http://"+host, "", "{}")
			if w.Code != http.StatusOK || !a.jobState().Dismissed || !strings.Contains(w.Body.String(), `"dismissed":true`) {
				t.Fatalf("dismiss: %s", w.Body)
			}
		})
	}
}

func TestHTTPPreferCaptureOverUpload(t *testing.T) {
	const album = "Scans"
	const host = "127.0.0.1:8787"
	const upload = `{"photoTakenTime":{"timestamp":"1310892118"},"creationTime":{"timestamp":"1310892119"}}`
	const capture = `{"photoTakenTime":{"timestamp":"1287876367"}}`
	photo := func(scale int, edit bool) string {
		im := image.NewGray(image.Rect(0, 0, 128*scale, 192*scale))
		for i := range im.Pix {
			x, y := i%im.Stride/scale, i/im.Stride/scale
			im.Pix[i] = byte((x/8+y/8)%2*180 + 30)
			if edit && x < 12 && y < 12 {
				im.Pix[i] = 120
			}
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, im, nil); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	for _, mode := range []string{"import", "repair", "different", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			a := openTest(t, nil)
			dir := albumFixture(t, album, map[string]string{
				"[UNSET].jpg":             photo(1, false),
				"[UNSET](1).jpg":          photo(1, true),
				"IMG_20090506_070809.jpg": string(jpegWithCaptureDate(t, "2001:02:03 04:05:06")),
				"IMG_20120501_121314.jpg": "\xff\xd8\xff\xd9",
			})
			add := func(part, folder string, entries map[string]string) {
				t.Helper()
				src := albumFixture(t, folder, entries)
				if err := os.Rename(filepath.Join(src, "takeout.zip"), filepath.Join(dir, part+".zip")); err != nil {
					t.Fatal(err)
				}
			}
			add("metadata", album, map[string]string{
				"[UNSET].supplemental-metadata.json":    upload,
				"[UNSET].supplemental-metadata(1).json": `{"photoTakenTime":{"timestamp":"1310892123"}}`,
				"IMG_20090506_070809.jpg.json":          upload,
				"IMG_20120501_121314.jpg.json":          upload,
			})
			settings, err := a.ConfigureSource("Photos", dir)
			if err != nil {
				t.Fatal(err)
			}
			post := func(route string) {
				t.Helper()
				w := request(a.Handler(host), "POST", "/api/"+route, host, "http://"+host, "", fmt.Sprintf(`{"sourceId":%q}`, settings.Active))
				if w.Code != http.StatusAccepted {
					t.Fatal(w.Body)
				}
				waitJob(t, a)
				if job := a.jobState(); job.Error != "" {
					t.Fatal(job.Error)
				}
			}
			entries := map[string]string{"original.jpg": photo(2, mode == "different"), "original.jpg.json": capture}
			if mode == "conflict" {
				entries["second.jpg"] = photo(3, false)
				entries["second.jpg.json"] = `{"photoTakenTime":{"timestamp":"1287876368"}}`
			}
			add("originals", album+"(1)", entries)
			post("import")
			if mode == "repair" {
				for _, item := range listSortedItems(t, a, "") {
					if item.Name != "[UNSET].jpg" && item.Name != "IMG_20090506_070809.jpg" {
						continue
					}
					item.Date = time.Unix(1310892118, 0)
					if err := a.root.Chtimes(item.Paths[0], item.Date, item.Date); err != nil {
						t.Fatal(err)
					}
					if err := a.store.Put(item); err != nil {
						t.Fatal(err)
					}
				}
				post("recover-missing")
				post("recover-missing")
				if !strings.HasPrefix(a.jobState().Detail, "0 dates corrected") {
					t.Fatalf("repair was not idempotent: %+v", a.jobState())
				}
			}
			want := map[string]time.Time{
				"[UNSET].jpg":             time.Unix(1287876367, 0),
				"[UNSET](1).jpg":          time.Unix(1310892123, 0),
				"IMG_20090506_070809.jpg": time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC),
				"IMG_20120501_121314.jpg": time.Date(2012, 5, 1, 12, 13, 14, 0, time.UTC),
			}
			if mode == "different" || mode == "conflict" {
				want["[UNSET].jpg"] = time.Unix(1310892118, 0)
			}
			if mode == "different" {
				want["[UNSET](1).jpg"] = time.Unix(1287876367, 0)
			}
			for _, item := range listSortedItems(t, a, "") {
				date, ok := want[item.Name]
				if !ok {
					continue
				}
				info, err := a.root.Stat(item.Paths[0])
				if err != nil {
					t.Fatal(err)
				}
				if !item.Date.Equal(date) || !info.ModTime().Equal(date) {
					t.Errorf("%s catalog %v file %v want %v", item.Name, item.Date, info.ModTime(), date)
				}
				if mode == "conflict" && item.Name == "[UNSET].jpg" && len(item.Warnings) == 0 {
					t.Error("missing conflict warning")
				}
				delete(want, item.Name)
			}
			if len(want) > 0 {
				t.Fatalf("missing items: %v", want)
			}
		})
	}
}
