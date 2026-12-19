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
	for y := 0; y < 960; y++ {
		for x := 0; x < 480; x++ {
			img.SetRGBA(x, y, color.RGBA{100, 220, 40, 255})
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
	var row map[string]json.RawMessage
	var mu sync.Mutex
	var puts, reads, writes int
	corrupt := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		key := r.URL.Path
		switch r.Method {
		case "HEAD":
			if key != mediaKey {
				t.Errorf("unexpected HEAD %s", key)
			}
			return
		case "GET":
			reads++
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
			if !strings.HasPrefix(key, thumbKey) || r.Header.Get("If-None-Match") != "*" || r.Header.Get("Content-Type") != "image/webp" {
				t.Errorf("unsafe preview upload %s %v", key, r.Header)
			}
			puts++
			if objects[key] != nil {
				w.WriteHeader(412)
				_, _ = io.WriteString(w, "<Error><Code>PreconditionFailed</Code></Error>")
				return
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			objects[key] = data
			return
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		switch r.Header.Get("X-Amz-Target") {
		case "DynamoDB_20120810.DescribeTable":
			_, _ = io.WriteString(w, browseDescription)
		case "DynamoDB_20120810.GetItem":
			var in struct{ Key map[string]map[string]string }
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
			}
			if in.Key["SK"]["S"] == "CONTROL" {
				_, _ = fmt.Fprintf(w, `{"Item":{"PK":{"S":"LIBRARY#test"},"SK":{"S":"CONTROL"},"schemaVersion":{"N":"2"},"generation":{"N":"1"},"state":{"S":"ready"},"catalogId":{"S":"original"},"sequence":{"N":"%d"}}}`, writes)
			} else {
				_, _ = io.WriteString(w, "{}")
			}
		case "DynamoDB_20120810.Query":
			if err := json.NewEncoder(w).Encode(map[string]any{"Items": []any{row}}); err != nil {
				t.Error(err)
			}
		case "DynamoDB_20120810.TransactWriteItems":
			var in struct {
				TransactItems []struct {
					Put struct {
						Item                      map[string]json.RawMessage
						ConditionExpression       string
						ExpressionAttributeValues map[string]json.RawMessage
					}
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
				return
			}
			if len(in.TransactItems) != 3 {
				t.Errorf("unexpected facet writes")
				return
			}
			put := in.TransactItems[1].Put
			if writes > 0 && (put.ConditionExpression != "#rev = :rev" || !bytes.Equal(put.ExpressionAttributeValues[":rev"], row["revision"]) || bytes.Equal(put.Item["revision"], row["revision"])) {
				t.Error("unprotected backfill")
			}
			row = put.Item
			writes++
			_, _ = io.WriteString(w, "{}")
		default:
			t.Errorf("unexpected operation %s", r.Header.Get("X-Amz-Target"))
		}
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
	if !onlyItem(t, app).Migrated || puts != 2 || reads != 3 || writes != 1 {
		t.Fatalf("migration: %+v %s", app.jobState(), row["thumbnails"])
	}
	check("320", 160, 320)
	check("1280", 480, 960)
	const host = "127.0.0.1:8787"
	backfill := func() {
		t.Helper()
		mu.Unlock()
		defer mu.Lock()
		resp := request(app.Handler(host), "POST", "/api/previews/backfill", host, "http://"+host, "", `{"confirm":true}`)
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
	corrupt = true
	backfill()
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
	backfill()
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
	if writes != 3 || reads != 7 || puts != 5 {
		t.Fatal("repeated ready work")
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
	if err = c.generatePreviews(t.Context(), row, a, f); err == nil || !strings.Contains(err.Error(), "verification") || len(row) != 0 {
		t.Fatalf("accepted changed file %v %+v", err, row)
	}
	a.Size = 64<<20 + 1
	if err = c.generatePreviews(t.Context(), row, a, nil); err == nil || !strings.Contains(err.Error(), "64 MiB") {
		t.Fatal(err)
	}
}
