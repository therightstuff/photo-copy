package catalog

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestPreviewSettingsInBucket(t *testing.T) {
	var mu sync.Mutex
	var stored []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/bucket/prefix/library/configuration/thumbnails.json" {
			t.Errorf("unexpected key %s", r.URL.Path)
		}
		switch r.Method {
		case "GET":
			if stored == nil {
				w.WriteHeader(404)
				_, _ = io.WriteString(w, "<Error><Code>NoSuchKey</Code></Error>")
				return
			}
			w.Header().Set("ETag", `"version"`)
			_, _ = w.Write(stored)
		case "PUT":
			if stored != nil {
				w.WriteHeader(412)
				return
			}
			if r.Header.Get("If-None-Match") != "*" || r.Header.Get("Content-Type") != "application/json" {
				t.Error("unsafe creation")
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			stored = data
		default:
			t.Errorf("unexpected %s", r.Method)
		}
	}))
	defer server.Close()
	cfg := aws.Config{Region: "us-east-1", Credentials: aws.AnonymousCredentials{}}
	c := &AWSCloud{version: 2, bucket: "bucket", s3: s3.NewFromConfig(cfg, func(o *s3.Options) { o.BaseEndpoint = aws.String(server.URL); o.UsePathStyle = true })}
	app := &App{cloud: c, opts: Options{Prefix: "prefix", Library: "library"}}
	const host = "localhost:8000"
	handler := app.Handler(host)
	fetch := func(want previewSettings) {
		t.Helper()
		res := request(handler, "GET", "/api/previews/settings", host, "", "", "")
		var response struct{ Settings previewSettings }
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &response) != nil || response.Settings != want {
			t.Fatalf("settings: %s", res.Body.String())
		}
	}
	fetch(previewSettings{256, 65, 1024, 75})
	save := func(settings previewSettings, code int) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"settings": settings})
		if err != nil {
			t.Fatal(err)
		}
		res := request(handler, "POST", "/api/previews/settings", host, "http://"+host, "", string(data))
		if res.Code != code {
			t.Fatalf("save: %d %s", res.Code, res.Body.String())
		}
	}
	save(previewSettings{321, 65, 1024, 75}, 400)
	save(previewSettings{96, 1, 400, 101}, 400)
	chosen := previewSettings{192, 60, 800, 70}
	save(chosen, 200)
	save(defaultPreviews(), 409)
	fetch(chosen)
	mu.Lock()
	stored = []byte(`{"thumbnailSize":0}`)
	mu.Unlock()
	res := request(handler, "GET", "/api/previews/settings", host, "", "", "")
	if res.Code != 502 {
		t.Fatal("accepted malformed stored settings")
	}
}
