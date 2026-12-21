package catalog

import (
	"net/http"
	"sync"
)

// DisconnectHandler drains access to the workspace before releasing its files.
// forget must persist the startup change before Close. closed signals the host
// to shut down even if releasing a file failed.
func (a *App) DisconnectHandler(host string, next http.Handler, forget func() error, closed func(error)) http.Handler {
	var requests sync.RWMutex
	var disconnected bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/disconnect", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Confirmed bool
			Workspace string
		}
		if !decode(w, r, &body) {
			return
		}
		opts, _ := a.storageSnapshot()
		if !body.Confirmed || body.Workspace != opts.Workspace {
			http.Error(w, "Confirm the current workspace before disconnecting.", http.StatusBadRequest)
			return
		}
		if !requests.TryLock() {
			http.Error(w, "Workspace in use. Wait for other requests to finish and try again.", http.StatusConflict)
			return
		}
		defer requests.Unlock()
		if disconnected || !a.gate.TryLock() {
			http.Error(w, "Wait for active work to finish before disconnecting.", http.StatusConflict)
			return
		}
		defer a.gate.Unlock()
		if err := forget(); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		disconnected = true
		err := a.Close()
		closed(err)
		if err != nil {
			http.Error(w, "Workspace settings cleared, but closing failed. Check the terminal before removing files.", http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		requests.RLock()
		defer requests.RUnlock()
		if disconnected {
			http.Error(w, "Workspace disconnected", http.StatusGone)
			return
		}
		next.ServeHTTP(w, r)
	})
	return localHandler(mux, host)
}
