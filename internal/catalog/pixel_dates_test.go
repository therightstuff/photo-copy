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
