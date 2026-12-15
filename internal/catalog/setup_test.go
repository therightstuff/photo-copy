package catalog

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebSetupUsesPrivateSessionAndValidatesBeforeOpening(t *testing.T) {
	host := "127.0.0.1:8787"
	calls := 0
	workspace := filepath.Join(t.TempDir(), "new-library")
	handler := SetupHandler(host, "secret", workspace, "saved-bucket / catalog", func(path string, reuse bool) error {
		calls++
		if path != workspace || !reuse {
			t.Fatalf("wrong choices: %q %v", path, reuse)
		}
		return nil
	})
	for _, tc := range []struct {
		method, path, requestHost, origin, token, body string
		code                                           int
	}{
		{"GET", "/api/setup", host, "", "", "", 401},
		{"GET", "/api/setup", "attacker.example", "", "secret", "", 403},
		{"POST", "/api/setup", host, "https://attacker.example", "secret", `{}`, 403},
		{"POST", "/api/setup", host, "http://" + host, "secret", `{"workspace":""}`, 409},
		{"POST", "/api/setup", host, "http://" + host, "secret", `{"workspace":"x","unexpected":true}`, 400},
	} {
		response := request(handler, tc.method, tc.path, tc.requestHost, tc.origin, tc.token, tc.body)
		if response.Code != tc.code {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, response.Code, response.Body.String())
		}
	}
	if calls != 0 {
		t.Fatal("invalid request opened a workspace")
	}
	response := request(handler, "GET", "/api/setup", host, "", "secret", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "put nothing in it yourself") || !strings.Contains(response.Body.String(), "catalog.db") {
		t.Fatal(response.Body.String())
	}
	body, err := json.Marshal(map[string]any{"workspace": workspace, "useSavedDestination": true})
	if err != nil {
		t.Fatal(err)
	}
	response = request(handler, "POST", "/api/setup", host, "http://"+host, "secret", string(body))
	if response.Code != http.StatusOK || calls != 1 {
		t.Fatalf("setup: %d %s", response.Code, response.Body.String())
	}
}

func TestWorkspaceSelectionRequiresEmptyOrPreviousWorkspace(t *testing.T) {
	root := t.TempDir()
	empty := filepath.Join(root, "empty")
	if err := os.Mkdir(empty, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := ValidateWorkspacePath(filepath.Join(root, "new"))
	if err != nil || path != filepath.Join(root, "new") {
		t.Fatal(path, err)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("validation created a folder", err)
	}
	if _, err = ValidateWorkspacePath(empty); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(empty, "takeout.zip"), []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = ValidateWorkspacePath(empty); err == nil {
		t.Fatal("accepted ZIP source as workspace")
	}
	if err = os.WriteFile(filepath.Join(empty, "catalog.db"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = ValidateWorkspacePath(empty); err == nil {
		t.Fatal("accepted incomplete workspace")
	}
	if err = os.Mkdir(filepath.Join(empty, "media"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = ValidateWorkspacePath(empty); err != nil {
		t.Fatal(err)
	}
}
