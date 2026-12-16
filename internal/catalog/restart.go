package catalog

import (
	"crypto/rand"
	"net/http"
)

// RestartHandler protects process control with the same loopback and origin
// checks as the library. The callback must enqueue restart without blocking.
func RestartHandler(host string, next http.Handler, restart func() bool) http.Handler {
	instance := rand.Text()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/instance", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]string{"instance": instance}) })
	mux.HandleFunc("POST /api/restart", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Confirmed bool `json:"confirmed"`
		}
		if !decode(w, r, &body) {
			return
		}
		if !body.Confirmed {
			http.Error(w, "Confirm restart first", http.StatusBadRequest)
			return
		}
		if !restart() {
			http.Error(w, "Restart already requested", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		writeJSON(w, map[string]string{"instance": instance})
	})
	mux.Handle("/", next)
	return localHandler(mux, host)
}
