package catalog

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

//go:embed web/*
var web embed.FS

// Handler serves a token-authenticated UI for exactly the listener's loopback host.
func (a *App) Handler(host, token string) http.Handler {
	mux := http.NewServeMux()
	a.storageRoutes(mux)
	a.sourceRoutes(mux)
	mux.HandleFunc("GET /setup.html", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/", http.StatusTemporaryRedirect) })
	mux.HandleFunc("GET /api/items", a.list)
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, _ *http.Request) {
		takeoutDir, err := a.store.TakeoutDirectory()
		if err != nil {
			http.Error(w, "Cannot read workspace settings", http.StatusInternalServerError)
			return
		}
		opts, cloud := a.storageSnapshot()
		writeJSON(w, map[string]any{"takeoutDirectory": takeoutDir, "job": a.jobState(), "cloud": cloud != nil, "library": opts.Library, "bucket": opts.Bucket, "table": opts.Table})
	})
	mux.HandleFunc("POST /api/import", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Path string `json:"path"`
		}
		if !decode(w, r, &body) {
			return
		}
		if strings.TrimSpace(body.Path) == "" {
			accepted(w, a.ImportSource())
			return
		}
		accepted(w, a.ImportTakeout(body.Path))
	})
	mux.HandleFunc("POST /api/refresh", func(w http.ResponseWriter, _ *http.Request) { accepted(w, a.Refresh()) })
	mux.HandleFunc("POST /api/edit", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			IDs      []string `json:"ids"`
			Category string   `json:"category"`
			Tags     []string `json:"tags"`
		}
		if !decode(w, r, &body) || !selection(w, body.IDs) {
			return
		}
		if err := a.Edit(body.IDs, body.Category, body.Tags); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/migrate", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			IDs []string `json:"ids"`
		}
		if !decode(w, r, &body) || !selection(w, body.IDs) {
			return
		}
		for _, id := range body.IDs {
			if _, err := a.store.Get(id); err != nil {
				http.Error(w, "Unknown media ID", http.StatusBadRequest)
				return
			}
		}
		accepted(w, a.Migrate(body.IDs))
	})
	mux.HandleFunc("POST /api/resolve", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID        string `json:"id"`
			KeepLocal bool   `json:"keepLocal"`
		}
		if !decode(w, r, &body) {
			return
		}
		if !validID(body.ID) {
			http.Error(w, "Invalid media ID", http.StatusBadRequest)
			return
		}
		accepted(w, a.Resolve(body.ID, body.KeepLocal))
	})
	mux.HandleFunc("GET /api/media/{id}", a.preview)
	staticRoutes(mux)
	return privateHandler(mux, host, token)
}

func staticRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/directories", browseDirectories)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		name := "web/index.html"
		switch r.URL.Path {
		case "/":
		case "/app.js":
			name = "web/app.js"
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case "/picker.js":
			name = "web/picker.js"
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case "/setup.js":
			name = "web/setup.js"
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case "/setup.html":
			name = "web/setup.html"
		case "/style.css":
			name = "web/style.css"
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		default:
			http.NotFound(w, r)
			return
		}
		data, err := web.ReadFile(name)
		if err != nil {
			http.Error(w, "UI unavailable", http.StatusInternalServerError)
			return
		}
		if strings.HasSuffix(name, ".html") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		}
		_, _ = w.Write(data)
	})
}

func privateHandler(mux *http.ServeMux, host, token string) http.Handler {
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Session-Token")), []byte(token)) != 1 {
			http.Error(w, "Open the launch URL printed in the terminal.", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: sessionCookie(host), Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		writeJSON(w, map[string]bool{"ok": true})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; media-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if r.Host != host {
			http.Error(w, "Invalid host", http.StatusForbidden)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" && r.Header.Get("Origin") != "http://"+host {
			http.Error(w, "Invalid origin", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/session" {
			cookie, err := r.Cookie(sessionCookie(host))
			if err != nil || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(token)) != 1 {
				http.Error(w, "Open the launch URL printed in the terminal.", http.StatusUnauthorized)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "JSON required", http.StatusUnsupportedMediaType)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return false
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "Exactly one JSON value required", http.StatusBadRequest)
		return false
	}
	return true
}
func selection(w http.ResponseWriter, ids []string) bool {
	if len(ids) == 0 || len(ids) > 500 {
		http.Error(w, "Select 1–500 items", http.StatusBadRequest)
		return false
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if !validID(id) || seen[id] {
			http.Error(w, "Invalid or repeated media ID", http.StatusBadRequest)
			return false
		}
		seen[id] = true
	}
	return true
}
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
func accepted(w http.ResponseWriter, err error) {
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusAccepted)
	writeJSON(w, map[string]bool{"accepted": true})
}

func (a *App) list(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	offset, _ := strconv.Atoi(query.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	limit := 40
	items := []Item{}
	tags := map[string]bool{}
	categories := map[string]bool{}
	total, matched, migrated, dirty := 0, 0, 0, 0
	err := a.store.Each(func(i Item) error {
		if err := r.Context().Err(); err != nil {
			return err
		}
		if source := query.Get("source"); source != "" && !sourceMatches(i, source) {
			return nil
		}
		total++
		if i.Migrated {
			migrated++
		}
		if i.Dirty {
			dirty++
		}
		for _, t := range i.Tags {
			tags[t] = true
		}
		if i.Category != "" {
			categories[i.Category] = true
		}
		switch query.Get("status") {
		case "pending":
			if i.Migrated {
				return nil
			}
		case "migrated":
			if !i.Migrated {
				return nil
			}
		case "dirty":
			if !i.Dirty {
				return nil
			}
		case "error":
			if i.Error == "" {
				return nil
			}
		}
		if tag := query.Get("tag"); tag != "" && !slices.Contains(i.Tags, tag) {
			return nil
		}
		if cat := query.Get("category"); cat != "" && i.Category != cat {
			return nil
		}
		if q := strings.ToLower(query.Get("q")); q != "" && !strings.Contains(strings.ToLower(i.Name+" "+strings.Join(i.Paths, " ")+" "+i.Category+" "+strings.Join(i.Tags, " ")), q) {
			return nil
		}
		date := i.Date.Format("2006-01-02")
		if after := query.Get("after"); after != "" && date < after {
			return nil
		}
		if before := query.Get("before"); before != "" && date > before {
			return nil
		}
		if matched >= offset && len(items) < limit {
			items = append(items, i)
		}
		matched++
		return nil
	})
	if err != nil {
		http.Error(w, "Cannot read local catalog", http.StatusInternalServerError)
		return
	}
	ts, cs, vocabErr := a.store.Vocabulary()
	if vocabErr != nil {
		http.Error(w, "Cannot read saved labels", http.StatusInternalServerError)
		return
	}
	for _, t := range ts {
		tags[t] = true
	}
	for _, c := range cs {
		categories[c] = true
	}
	ts, cs = []string{}, []string{}
	for t := range tags {
		ts = append(ts, t)
	}
	for c := range categories {
		cs = append(cs, c)
	}
	slices.Sort(ts)
	slices.Sort(cs)
	writeJSON(w, map[string]any{"items": items, "tags": ts, "categories": cs, "total": total, "matched": matched, "migrated": migrated, "dirty": dirty, "offset": offset, "limit": limit})
}

func (a *App) preview(w http.ResponseWriter, r *http.Request) {
	item, err := a.store.Get(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mediaType(item.Name))
	for _, path := range item.Paths {
		f, e := a.root.Open(path)
		if e != nil {
			continue
		}
		info, e := f.Stat()
		if e != nil || !info.Mode().IsRegular() {
			_ = f.Close()
			continue
		}
		http.ServeContent(w, r, item.Name, info.ModTime(), f)
		_ = f.Close()
		return
	}
	cloud := a.cloudClient()
	if cloud == nil || !item.Migrated {
		http.Error(w, "Local media unavailable; refresh cloud to check its remote copy", http.StatusNotFound)
		return
	}
	out, err := cloud.Read(r.Context(), item.Asset, r.Header.Get("Range"))
	if err != nil {
		http.Error(w, "Cloud media unavailable", http.StatusBadGateway)
		return
	}
	defer func() { _ = out.Body.Close() }()
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.FormatInt(out.Length, 10))
	if out.Range != "" {
		w.Header().Set("Content-Range", out.Range)
		w.WriteHeader(206)
	}
	_, _ = io.Copy(w, out.Body)
}

func sessionCookie(host string) string { return "photo-copy-" + strings.ReplaceAll(host, ":", "-") }
