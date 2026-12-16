package catalog

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// WorkspaceExplanation defines the working directory contract in both setup interfaces.
const WorkspaceExplanation = "A workspace is the app's working folder on this host: it stores extracted photos/videos, saved tags, and migration progress. For a new library, choose an empty folder or a path that does not exist yet; put nothing in it yourself. The app creates catalog.db (the local catalog and settings) and media/ (extracted media, with a separate directory per source). To reopen a library, choose its previous workspace containing catalog.db and media/. Keep original Takeout ZIPs in a separate source folder outside the workspace. Allow enough free space for the extracted media. Changing workspace opens another library; it does not move or delete existing files."

// ValidateWorkspacePath distinguishes a new empty folder from an existing app workspace.
func ValidateWorkspacePath(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("workspace path is required")
	}
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, path[2:])
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(absolute)
	if os.IsNotExist(err) {
		return absolute, nil
	}
	if err != nil {
		return "", fmt.Errorf("read workspace folder: %w", err)
	}
	if len(entries) == 0 {
		return absolute, nil
	}
	info, err := os.Stat(filepath.Join(absolute, "catalog.db"))
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("choose an empty/new folder, or an existing photo-copy workspace containing catalog.db and media/; keep Takeout ZIPs in a separate source folder")
	}
	media, err := os.Stat(filepath.Join(absolute, "media"))
	if err != nil || !media.IsDir() {
		return "", fmt.Errorf("existing workspace must contain media/ alongside catalog.db; restore the complete workspace backup")
	}
	return absolute, nil
}

// SetupHandler provides workspace setup before a catalog exists, using the same loopback host and origin checks as the library.
func SetupHandler(host, workspace, destination string, open func(string, bool) error) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/setup", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"workspace": workspace, "explanation": WorkspaceExplanation, "destination": destination})
	})
	mux.HandleFunc("POST /api/setup", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Workspace           string `json:"workspace"`
			UseSavedDestination bool   `json:"useSavedDestination"`
		}
		if !decode(w, r, &body) {
			return
		}
		path, err := ValidateWorkspacePath(body.Workspace)
		if err == nil {
			err = open(path, body.UseSavedDestination)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/setup.html", http.StatusTemporaryRedirect)
	})
	staticRoutes(mux)
	return localHandler(mux, host)
}
