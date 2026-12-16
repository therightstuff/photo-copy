package catalog

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func browseDirectories(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" || path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			http.Error(w, "Cannot locate home directory", http.StatusInternalServerError)
			return
		}
		path = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(path, "~"), "/"))
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		http.Error(w, "Invalid directory", http.StatusBadRequest)
		return
	}
	entries, err := os.ReadDir(absolute)
	if err != nil {
		http.Error(w, "Cannot read directory; choose an accessible folder or paste its path", http.StatusBadRequest)
		return
	}
	directories := []map[string]string{}
	for _, entry := range entries {
		if err := r.Context().Err(); err != nil {
			return
		}
		child := filepath.Join(absolute, entry.Name())
		info, err := os.Stat(child)
		if err == nil && info.IsDir() {
			directories = append(directories, map[string]string{"name": entry.Name(), "path": child})
		}
	}
	writeJSON(w, map[string]any{"path": absolute, "parent": filepath.Dir(absolute), "directories": directories})
}
