package catalog

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"golang.org/x/image/webp"
)

func TestMigrateAndBackfillPreviews(t *testing.T) {
	var original bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 480, 960))
	noise := rand.New(rand.NewPCG(1, 2))
	for y := 0; y < 960; y++ {
		for x := 0; x < 480; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(noise.Uint32()), uint8(noise.Uint32()), uint8(noise.Uint32()), 255})
		}
	}
	if err := png.Encode(&original, img); err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("%x", sha256.Sum256(original.Bytes()))
	const prefix = "/synthetic/photo-copy/test/"
	mediaKey := prefix + "media/" + id
	thumbKey := prefix + "thumbnails/v1/" + id + "/"
	objects := map[string][]byte{mediaKey: original.Bytes()}
	configKey := prefix + "configuration/thumbnails.json"
	objects[configKey] = []byte(`{"thumbnailSize":320,"thumbnailQuality":100,"previewSize":1280,"previewQuality":100}`)
	g := newGalleryTable(0)
	versions := map[string][][]byte{}
	var row galleryRow
	var mu sync.Mutex
	var puts, reads, writes int
	corrupt := false
	var onOriginalRead func()
	metadata := map[string]http.Header{}
	downsampling := false
	failVerification := false
	g.published = func(actions []galleryTransactionItem) {
		if len(actions) != 4 {
			t.Error("unexpected facet writes")
			return
		}
		put := actions[1].Put
		if writes > 0 && (put.ConditionExpression != "#rev = :rev" || !bytes.Equal(put.ExpressionAttributeValues[":rev"], row["revision"]) || bytes.Equal(put.Item["revision"], row["revision"])) {
			t.Error("unprotected backfill")
		}
		row = put.Item
		writes++
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		key := r.URL.Path
		if key == configKey {
			if r.Method == "PUT" {
				if r.Header.Get("If-Match") != `"current"` {
					w.WriteHeader(412)
					return
				}
				data, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				objects[key] = data
				return
			}
			w.Header().Set("ETag", `"current"`)
			_, _ = w.Write(objects[key])
			return
		}
		if r.Method != "POST" && !strings.HasPrefix(g.owner(id), "PRODUCER#") {
			t.Errorf("unclaimed %s %s", r.Method, key)
		}
		switch r.Method {
		case "HEAD":
			if key != mediaKey {
				t.Errorf("unexpected HEAD %s", key)
			}
			return
		case "GET":
			reads++
			if downsampling && key == mediaKey {
				t.Error("read original during downsampling")
			}
			w.Header().Set("ETag", `"current"`)
			for name, values := range metadata[key] {
				if strings.HasPrefix(name, "X-Amz-Meta-") {
					w.Header().Set(name, values[0])
				}
			}
			if failVerification && metadata[key] != nil {
				failVerification = false
				_, _ = w.Write([]byte("broken"))
				return
			}
			if key == mediaKey && onOriginalRead != nil {
				onOriginalRead()
			}
			if corrupt && key == thumbKey+"1280.webp" {
				bad := bytes.Clone(objects[key])
				bad[len(bad)-1] ^= 1
				_, _ = w.Write(bad)
				return
			}
			if objects[key] == nil {
				t.Errorf("missing %s", key)
			}
			_, _ = w.Write(objects[key])
			return
		case "PUT":
			if downsampling {
				if r.Header.Get("If-Match") != `"current"` || len(objects[key]) == 0 {
					t.Error("unprotected replacement")
				}
				metadata[key] = r.Header.Clone()
			} else if r.Header.Get("If-None-Match") != "*" {
				t.Error("unprotected creation")
			}
			if !strings.HasPrefix(key, thumbKey) || r.Header.Get("Content-Type") != "image/webp" {
				t.Errorf("unsafe preview upload %s %v", key, r.Header)
			}
			puts++
			if !downsampling && objects[key] != nil {
				w.WriteHeader(412)
				_, _ = io.WriteString(w, "<Error><Code>PreconditionFailed</Code></Error>")
				return
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			objects[key] = data
			versions[key] = append(versions[key], bytes.Clone(data))
			return
		}
		g.serve(t, w, r)
	}))
	defer server.Close()
	cfg := aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}
	cloud := &AWSCloud{ddb: dynamodb.NewFromConfig(cfg, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String(server.URL) }), s3: s3.NewFromConfig(cfg, func(o *s3.Options) { o.BaseEndpoint = aws.String(server.URL); o.UsePathStyle = true }), bucket: "synthetic", table: "gallery", library: "test"}
	app, err := Open(t.Context(), Options{Workspace: t.TempDir(), CatalogVersion: 2, Region: cfg.Region, Library: "test", Bucket: cloud.bucket, Table: cloud.table}, cloud)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()
	path := filepath.Join(app.root.Name(), "photo.png")
	if err = os.WriteFile(path, original.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if err = app.discover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = app.review([]string{id}, "ready"); err != nil {
		t.Fatal(err)
	}
	if err = app.Migrate([]string{id}); err != nil {
		t.Fatal(err)
	}
	waitJob(t, app)
	mu.Lock()
	defer mu.Unlock()
	check := func(width string, w, h int) {
		t.Helper()
		data := objects[thumbKey+width+".webp"]
		decoded, err := webp.Decode(bytes.NewReader(data))
		if err != nil || decoded.Bounds() != image.Rect(0, 0, w, h) {
			t.Fatalf("invalid %s WebP: %v", width, err)
		}
		var thumbs struct {
			M map[string]struct{ M map[string]map[string]any }
		}
		if err = json.Unmarshal(row["thumbnails"], &thumbs); err != nil {
			t.Fatal(err)
		}
		m := thumbs.M[width].M
		if m["status"]["S"] != "ready" || m["recipe"]["N"] != "1" || m["width"]["N"] != fmt.Sprint(w) || m["height"]["N"] != fmt.Sprint(h) || m["sha256"]["S"] != fmt.Sprintf("%x", sha256.Sum256(data)) {
			t.Fatalf("bad status %v", m)
		}
	}
	if app.jobState().MigrationBytes != int64(original.Len()) || !onlyItem(t, app).Migrated || puts != 2 || reads != 3 || writes != 1 {
		t.Fatalf("migration: %+v %s", app.jobState(), row["thumbnails"])
	}
	check("320", 160, 320)
	check("1280", 480, 960)
	const host = "127.0.0.1:8787"
	handler := app.Handler(host)
	sample := request(handler, "POST", "/api/previews/sample", host, "http://"+host, "", fmt.Sprintf(`{"ids":[%q],"settings":{"thumbnailSize":320,"thumbnailQuality":100,"previewSize":1280,"previewQuality":100}}`, id))
	var measured struct{ Count, Thumbnail, Preview int }
	if err = json.Unmarshal(sample.Body.Bytes(), &measured); err != nil || measured.Count != 1 || measured.Thumbnail != len(objects[thumbKey+"320.webp"]) || measured.Preview != len(objects[thumbKey+"1280.webp"]) {
		t.Fatalf("sample: %s", sample.Body.String())
	}

	activity := func() string {
		job := app.jobState()
		resp := request(handler, "GET", "/api/activity/"+job.ID+"/1", host, "", "", "")
		var text string
		if err := json.Unmarshal(resp.Body.Bytes(), &text); err != nil {
			t.Errorf("read activity: %v", err)
		}
		return text
	}
	backfill := func() {
		t.Helper()
		mu.Unlock()
		defer mu.Lock()
		resp := request(handler, "POST", "/api/previews/backfill", host, "http://"+host, "", `{"confirm":true}`)
		if resp.Code != 202 {
			t.Fatal(resp.Body.String())
		}
		waitJob(t, app)
	}
	// Simulate an existing pending catalog with no previews.
	row["thumbnails"] = json.RawMessage(`{"M":{"320":{"M":{"recipe":{"N":"1"},"status":{"S":"pending"}}},"1280":{"M":{"recipe":{"N":"1"},"status":{"S":"pending"}}}}}`)
	row["future"] = json.RawMessage(`{"S":"keep"}`)
	delete(objects, thumbKey+"320.webp")
	delete(objects, thumbKey+"1280.webp")
	assertBlocked := func(job func()) {
		t.Helper()
		for _, race := range []string{"purging", "absent", "restored"} {
			beforeReads, beforePuts, beforeWrites := reads, puts, writes
			wantOwner := ""
			// Change the candidate after listing or selection, immediately before acquisition.
			g.before = func(actions []galleryTransactionItem) {
				g.before = nil
				if len(actions) != 2 || actions[1].Put == nil {
					t.Error("expected writer acquisition")
				}
				switch race {
				case "purging":
					wantOwner = "PURGE#pending"
					if !g.claim(id, wantOwner) {
						t.Error("stranded lock")
					}
					delete(g.rows, "MEDIA#"+id)
				case "absent":
					delete(g.rows, "MEDIA#"+id)
				case "restored":
					restored := maps.Clone(row)
					restored["revision"] = wireString("restored")
					restored["data"] = wireString(strings.Replace(wireText(row, "data"), wireText(row, "revision"), "restored", 1))
					g.rows["MEDIA#"+id] = restored
				}
			}
			job()
			if g.before != nil || reads != beforeReads || puts != beforePuts || writes != beforeWrites || g.owner(id) != wantOwner {
				t.Fatalf("repair crossed %s: %+v", race, app.jobState())
			}
			delete(g.rows, "WRITE#"+id)
			g.rows["MEDIA#"+id] = row
		}
	}
	assertBlocked(backfill)
	corrupt = true
	backfill()
	partial := activity()
	for _, want := range []string{"Validating DynamoDB gallery catalog", "Scanning gallery", `Item 1 "photo.png" · Preparing 320 and 1280 px`, "Reading verified local original", "Decoding image", "Uploading 320 px WebP to S3 (160 × 320", "Verified 320 px WebP", "Verifying 1280 px WebP in S3", "Saving preview status to DynamoDB", "Preview failed: 1280px:"} {
		if !strings.Contains(partial, want) {
			t.Errorf("missing %q in %s", want, partial)
		}
	}
	if strings.Contains(partial, "Verified 1280") || strings.Contains(partial, "Previews ready") {
		t.Errorf("false success: %s", partial)
	}
	if app.jobState().Error == "" || !bytes.Contains(row["thumbnails"], []byte("preview_publish_failed")) || reads != 5 || writes != 2 {
		t.Fatalf("failed verification: %+v %s", app.jobState(), row["thumbnails"])
	}
	check("320", 160, 320)
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if local := onlyItem(t, app); local.Revision != local.CloudRevision || !bytes.Contains(row["revision"], []byte(local.Revision)) {
		t.Fatal("stale local revision")
	}
	if err = app.Edit([]string{id}, "Unpublished", nil); err != nil {
		t.Fatal(err)
	}
	draft := onlyItem(t, app)
	corrupt = false
	var live string
	onOriginalRead = func() {
		live = activity()
		if job := app.jobState(); !job.Running || job.CurrentFile != "photo.png" || !strings.HasPrefix(job.FileStep, "Downloading and verifying original from S3") {
			t.Errorf("wrong live phase: %+v", job)
		}
	}
	backfill()
	if !strings.Contains(live, `Item 1 "photo.png" · Downloading and verifying original from S3`) || strings.Contains(live, "Verified 1280") {
		t.Errorf("unexpected live activity: %s", live)
	}
	retry := activity()
	if strings.Contains(retry, "Encoding 320") || !strings.Contains(retry, "Verified 1280 px WebP") || !strings.Contains(retry, "Previews ready · 1 completed, 0 skipped, 0 incomplete") {
		t.Errorf("unexpected retry activity: %s", retry)
	}
	if app.jobState().Error != "" || puts != 5 || reads != 7 || writes != 3 || string(row["future"]) != `{"S":"keep"}` {
		t.Fatalf("retry: %+v %d %d %d", app.jobState(), puts, reads, writes)
	}
	check("320", 160, 320)
	check("1280", 480, 960)
	local := onlyItem(t, app)
	if local.Revision != draft.Revision || !local.Dirty || local.Category != "Unpublished" || bytes.Contains(row["data"], []byte("Unpublished")) || !bytes.Contains(row["revision"], []byte(local.CloudRevision)) {
		t.Fatal("lost local edit or stale cloud revision")
	}
	backfill()
	if text := activity(); !strings.Contains(text, "No previews to retry") || !strings.Contains(text, "0 completed, 1 skipped, 0 incomplete") {
		t.Errorf("unexpected skip activity: %s", text)
	}
	if writes != 3 || reads != 7 || puts != 5 {
		t.Fatal("repeated ready work")
	}
	// Legacy "ready" previews could have valid dimensions and a matching
	// catalog hash even when the VP8L pixel stream was unreadable.
	legacy := bytes.Clone(row["thumbnails"])
	broken := map[string][]byte{}
	for _, width := range []string{"320", "1280"} {
		key := thumbKey + width + ".webp"
		data := objects[key]
		bad := bytes.Clone(data)
		// Keep RIFF, chunk length and dimensions. Supply invalid tree data.
		copy(bad[25:], []byte{0x4f, 0, 0x20, 0x21, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
		if _, err := webp.DecodeConfig(bytes.NewReader(bad)); err != nil {
			t.Fatal(err)
		}
		if _, err := webp.Decode(bytes.NewReader(bad)); err == nil || err.Error() != "vp8l: invalid Huffman tree" {
			t.Fatalf("wrong fixture error: %v", err)
		}
		scaled, err := webp.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		repaired := bytes.NewBuffer(bytes.Clone(bad))
		if err = verifyLosslessPreview(repaired, scaled); err != nil {
			t.Fatal(err)
		}
		decoded, err := webp.Decode(repaired)
		if err != nil || decoded.Bounds() != scaled.Bounds() {
			t.Fatalf("invalid lossless fallback: %v", err)
		}
		legacy = bytes.ReplaceAll(legacy, []byte(fmt.Sprintf("%x", sha256.Sum256(data))), []byte(fmt.Sprintf("%x", sha256.Sum256(bad))))
		broken[key] = bad
	}
	mu.Unlock()
	settingsResp := request(handler, "POST", "/api/previews/settings", host, "http://"+host, "", `{"etag":"\"current\"","settings":{"thumbnailSize":256,"thumbnailQuality":65,"previewSize":1024,"previewQuality":75}}`)
	mu.Lock()
	if settingsResp.Code != 200 {
		t.Fatal(settingsResp.Body.String())
	}
	downsampling = true
	sizes := map[string]int{}
	for _, width := range []string{"320", "1280"} {
		sizes[width] = len(objects[thumbKey+width+".webp"])
	}
	run := func(body string, code int) {
		t.Helper()
		mu.Unlock()
		defer mu.Lock()
		resp := request(handler, "POST", "/api/previews/downsample", host, "http://"+host, "", body)
		if resp.Code != code {
			t.Fatalf("downsample %d: %s", resp.Code, resp.Body.String())
		}
		if code == 202 {
			waitJob(t, app)
		}
	}
	run(fmt.Sprintf(`{"ids":[%q]}`, id), 400)
	snapshot := app.selections.capture([]Item{local, {Asset: Asset{ID: strings.Repeat("a", 64)}}})
	body := fmt.Sprintf(`{"token":%q,"excluded":"Ag==","confirmed":true}`, snapshot.Token)
	assertBlocked(func() { run(body, 202) })
	failVerification = true
	run(body, 202)
	if app.jobState().Error == "" || writes != 3 || puts != 6 {
		t.Fatalf("unverified replacement: %+v %d %d", app.jobState(), writes, puts)
	}
	run(body, 202)
	if app.jobState().Error != "" || writes != 4 || puts != 7 {
		t.Fatalf("retry: %+v %d %d", app.jobState(), writes, puts)
	}
	for width, size := range sizes {
		data := objects[thumbKey+width+".webp"]
		if len(data) >= size || !bytes.Contains(row["thumbnails"], []byte(fmt.Sprintf("%x", sha256.Sum256(data)))) {
			t.Fatalf("invalid %s replacement: %d -> %d", width, size, len(data))
		}
	}
	for _, width := range []string{"320", "1280"} {
		key := thumbKey + width + ".webp"
		if len(versions[key]) != 3 || !bytes.Equal(versions[key][2], objects[key]) || bytes.Equal(versions[key][1], objects[key]) {
			t.Fatalf("wrong versions for %s", key)
		}
	}
	if item := onlyItem(t, app); item.Revision != draft.Revision || !item.Dirty || !bytes.Contains(row["revision"], []byte(item.CloudRevision)) {
		t.Fatal("changed draft or stale cloud revision")
	}
	before := reads
	run(fmt.Sprintf(`{"ids":[%q],"confirmed":true}`, id), 202)
	if app.jobState().Error != "" || reads != before || puts != 7 || writes != 4 {
		t.Fatal("recompressed optimized thumbnails")
	}
	row["thumbnails"] = legacy
	for key, bad := range broken {
		objects[key] = bad
		delete(metadata, key)
	}
	if err = os.WriteFile(path, []byte("different original"), 0600); err != nil {
		t.Fatal(err)
	}
	run(body, 202)
	if app.jobState().Error == "" || writes != 4 || puts != 7 || !strings.Contains(activity(), "restore a verified local original") {
		t.Fatalf("unsafe repair: %s", activity())
	}
	if err = os.WriteFile(path, original.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	run(body, 202)
	if app.jobState().Error != "" || writes != 5 || puts != 9 {
		t.Fatalf("repair failed: %+v %s", app.jobState(), activity())
	}
	check("320", 128, 256)
	check("1280", 480, 960)
	// A second profile must start from the verified local photo, even if the
	// current WebP decodes. Compare the bytes to a direct encode of the photo.
	mu.Unlock()
	settingsResp = request(handler, "POST", "/api/previews/settings", host, "http://"+host, "", `{"etag":"\"current\"","settings":{"thumbnailSize":128,"thumbnailQuality":55,"previewSize":640,"previewQuality":60}}`)
	mu.Lock()
	if settingsResp.Code != 200 {
		t.Fatal(settingsResp.Body.String())
	}
	run(body, 202)
	if app.jobState().Error != "" || writes != 6 || puts != 11 {
		t.Fatalf("second profile: %+v", app.jobState())
	}
	check("320", 64, 128)
	check("1280", 320, 640)
	expected, _, err := (rendition{128, 55}).encode(t.Context(), img)
	if err != nil || !bytes.Equal(expected, objects[thumbKey+"320.webp"]) {
		t.Fatal("grid was not encoded directly from the original")
	}

}

func TestPreviewSourceIntegrity(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "source")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err = f.WriteString("changed"); err != nil {
		t.Fatal(err)
	}
	c := &AWSCloud{}
	row := record{}
	a := Asset{Name: "x.jpg", ID: fmt.Sprintf("%x", sha256.Sum256([]byte("initial"))), Size: 7}
	if err = c.generatePreviews(t.Context(), row, a, f, nil, defaultPreviews()); err == nil || !strings.Contains(err.Error(), "verification") || len(row) != 0 {
		t.Fatalf("accepted changed file %v %+v", err, row)
	}
	a.Size = 64<<20 + 1
	if err = c.generatePreviews(t.Context(), row, a, nil, nil, defaultPreviews()); err == nil || !strings.Contains(err.Error(), "64 MiB") {
		t.Fatal(err)
	}
}

func TestPreviewDownloadProgress(t *testing.T) {
	app := openTest(t, nil)
	const interval = 64 << 20
	r := previewReader{Reader: strings.NewReader("abc"), read: interval - 2, total: interval + 1, progress: &previewProgress{app: app, item: 2, name: "video.mov"}}
	for i, want := range []string{"", `Downloading from S3 · 64 of 65 MiB`, `Downloading from S3 · 64 of 65 MiB`} {
		var b [1]byte
		if n, err := r.Read(b[:]); err != nil || n != 1 || b[0] != "abc"[i] {
			t.Fatalf("read %d: %v %d %q", i, err, n, b)
		}
		if got := app.jobState(); got.FileStep != want || (i > 0 && got.CurrentFile != "video.mov") {
			t.Errorf("read %d: file %q, step %q, want %q", i, got.CurrentFile, got.FileStep, want)
		}
	}
}
