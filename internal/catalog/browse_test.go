package catalog

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestNativeFolderPickerSelectionCancellationAndFailure(t *testing.T) {
	const host = "127.0.0.1:8787"
	for _, tc := range []struct {
		name, path string
		err        error
		code       int
		body       string
	}{
		{"selection", "/Photos/export", nil, 200, `"path":"/Photos/export"`},
		{"cancel", "", nil, 200, `"cancelled":true`},
		{"unavailable", "", errors.New("desktop unavailable"), 503, "desktop unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			mux := http.NewServeMux()
			mux.HandleFunc("POST /api/pick-folder", folderPickerHandler(func(ctx context.Context) (string, error) {
				calls++
				if ctx.Err() != nil {
					t.Fatal(ctx.Err())
				}
				return tc.path, tc.err
			}))
			handler := localHandler(mux, host)
			w := request(handler, "POST", "/api/pick-folder", host, "http://"+host, "", "")
			if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.body) || calls != 1 {
				t.Fatalf("response %d: %s, calls %d", w.Code, w.Body.String(), calls)
			}

		})
	}
}

func TestNativePickerRegisteredInSetupAndLibrary(t *testing.T) {
	const host = "127.0.0.1:8787"
	app := openTest(t, nil)
	for name, handler := range map[string]http.Handler{
		"setup":   SetupHandler(host, "", "", func(string, bool) error { return nil }),
		"library": app.Handler(host),
	} {
		t.Run(name, func(t *testing.T) {
			w := request(handler, "PUT", "/api/pick-folder", host, "http://"+host, "secret", "")
			if w.Code != 405 {
				t.Fatalf("native picker POST route missing: %d", w.Code)
			}
			w = request(handler, "POST", "/api/pick-folder", host, "https://attacker.example", "", "")
			if w.Code != 403 {
				t.Fatalf("unprotected picker: %d", w.Code)
			}
			w = request(handler, "GET", "/picker.js", host, "", "", "")
			if w.Code != 200 || !strings.Contains(w.Body.String(), `fetch("/api/pick-folder", { method: "POST" })`) || strings.Contains(w.Body.String(), `createElement("dialog")`) {
				t.Fatal("UI must open native picker, not a path dialog")
			}
		})
	}
}
