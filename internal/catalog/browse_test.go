package catalog

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestFolderPickerInLibraryAndSetup(t *testing.T) {
	dir := t.TempDir()
	child := filepath.Join(dir, "Export & photos")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "part.zip"), []byte("zip"), 0600); err != nil {
		t.Fatal(err)
	}
	const host = "127.0.0.1:8787"
	app := openTest(t, nil)
	for name, handler := range map[string]http.Handler{
		"library": app.Handler(host, "secret"),
		"setup":   SetupHandler(host, "secret", "", "", func(string, bool) error { return nil }),
	} {
		t.Run(name, func(t *testing.T) {
			endpoint := "/api/directories?path=" + url.QueryEscape(dir)
			if w := request(handler, "GET", endpoint, host, "", "", ""); w.Code != 401 {
				t.Fatalf("unauthenticated: %d", w.Code)
			}
			w := request(handler, "GET", endpoint, host, "", "secret", "")
			var result struct {
				Path, Parent string
				Directories  []struct{ Name, Path string }
			}
			if w.Code != 200 {
				t.Fatal(w.Body.String())
			}
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Path != dir || result.Parent != filepath.Dir(dir) || len(result.Directories) != 1 || result.Directories[0].Path != child {
				t.Fatalf("unexpected listing: %+v", result)
			}
			for _, path := range []string{child, filepath.Dir(dir)} {
				if w := request(handler, "GET", "/api/directories?path="+url.QueryEscape(path), host, "", "secret", ""); w.Code != 200 {
					t.Fatal(w.Body.String())
				}
			}
			if w := request(handler, "GET", "/api/directories?path="+url.QueryEscape(filepath.Join(dir, "missing")), host, "", "secret", ""); w.Code != 400 {
				t.Fatalf("missing: %d", w.Code)
			}
			if w := request(handler, "GET", "/picker.js", host, "", "", ""); w.Code != 200 {
				t.Fatalf("picker script: %d", w.Code)
			}
		})
	}
}
