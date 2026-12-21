package catalog

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/briandeitte/photo-copy/internal/media"
)

//go:embed web/*
var web embed.FS

// Handler serves the local UI for exactly the listener's loopback host.
func (a *App) Handler(host string) http.Handler {
	mux := http.NewServeMux()
	a.storageRoutes(mux)
	a.sourceRoutes(mux)
	a.activityRoutes(mux)
	a.previewRoutes(mux)
	mux.HandleFunc("GET /setup.html", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/", http.StatusTemporaryRedirect) })
	mux.HandleFunc("GET /api/items", a.list)
	mux.HandleFunc("POST /api/selection", a.restoreSelection)
	mux.HandleFunc("POST /api/selection/all", a.list)
	mux.HandleFunc("POST /api/selection/labels", a.selectionLabels)
	mux.HandleFunc("GET /api/selection/{token}", func(w http.ResponseWriter, r *http.Request) {
		if snapshot, ok := a.selections.lookup(w, r.PathValue("token")); ok {
			writeJSON(w, snapshot)
		}
	})
	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, _ *http.Request) {
		takeoutDir, err := a.store.TakeoutDirectory()
		if err != nil {
			http.Error(w, "Cannot read workspace settings", http.StatusInternalServerError)
			return
		}
		opts, cloud := a.storageSnapshot()
		workspaceID := sha256.Sum256([]byte(opts.Workspace))
		job := a.jobState()
		if len(job.MigratingIDs) > maxSelection || (job.Total > maxSelection && len(job.MigratingIDs) > 0) {
			job.Remaining = len(job.MigratingIDs)
			job.MigratingIDs = nil
		}
		writeJSON(w, map[string]any{"workspace": opts.Workspace, "workspaceId": hex.EncodeToString(workspaceID[:]), "posterInstaller": posterStatus(opts, cloud), "takeoutDirectory": takeoutDir, "job": job, "cloud": cloud != nil, "library": opts.Library, "bucket": opts.Bucket, "region": opts.Region, "prefix": opts.Prefix, "catalogVersion": opts.CatalogVersion, "table": opts.Table})
	})
	mux.HandleFunc("GET /api/import/plan", func(w http.ResponseWriter, _ *http.Request) {
		source, err := a.selectedSource()
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		plan, err := a.planImport(source)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, plan)
	})
	mux.HandleFunc("POST /api/import/choice", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ ID, Choice string }
		if decode(w, r, &body) {
			accepted(w, a.resolveDuplicate(body.ID, body.Choice))
		}
	})
	mux.HandleFunc("POST /api/import", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Path     string `json:"path"`
			SourceID string `json:"sourceId"`
			Replace  bool   `json:"replace"`
			Mode     string `json:"mode"`
		}
		if !decode(w, r, &body) {
			return
		}
		if body.SourceID != "" {
			if body.Replace && body.Mode == "" {
				body.Mode = "replace"
			}
			accepted(w, a.importSelected(body.SourceID, body.Mode))
			return
		}
		if strings.TrimSpace(body.Path) == "" {
			accepted(w, a.ImportSource())
			return
		}
		accepted(w, a.ImportTakeout(body.Path))
	})
	mux.HandleFunc("POST /api/recover-missing", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			SourceID   string `json:"sourceId"`
			GoogleOnly bool   `json:"googleOnly"`
		}
		if decode(w, r, &body) {
			mode := repairJPEGs
			if body.GoogleOnly {
				mode = googleDates
			}
			accepted(w, a.updatePhotoDates(body.SourceID, mode))
		}
	})
	mux.HandleFunc("POST /api/reimport", func(w http.ResponseWriter, _ *http.Request) { accepted(w, a.ReimportSource()) })
	mux.HandleFunc("POST /api/refresh", func(w http.ResponseWriter, _ *http.Request) { accepted(w, a.Refresh()) })
	mux.HandleFunc("POST /api/edit", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			metadataEdit
			selectionRef
		}
		if !decode(w, r, &body) || !a.resolveSelection(w, &body.IDs, body.selectionRef, true) {
			return
		}
		items, err := a.applyEdit(body.metadataEdit)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		if body.Token != "" {
			items = nil
		}
		writeJSON(w, map[string]any{"ok": true, "items": items})
	})
	mux.HandleFunc("POST /api/changes", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Action, ID string }
		if !decode(w, r, &body) {
			return
		}
		if err := a.replay(body.Action, body.ID); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/review", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			selectionRef
			ID, Action string
			IDs        []string
		}
		if !decode(w, r, &body) {
			return
		}
		if body.ID != "" {
			if body.IDs != nil {
				http.Error(w, "Supply either id or ids", http.StatusBadRequest)
				return
			}
			body.IDs = []string{body.ID}
		}
		if !a.resolveSelection(w, &body.IDs, body.selectionRef, true) {
			return
		}
		if len(body.IDs) > maxSelection && body.Action != "ready" && body.Action != "trash" && body.Action != "restore" {
			http.Error(w, "This action supports at most 640 items", http.StatusBadRequest)
			return
		}
		if err := a.review(body.IDs, body.Action); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /api/migrations/active", func(w http.ResponseWriter, r *http.Request) {
		j := a.jobState()
		if j.ID != r.URL.Query().Get("job") {
			http.Error(w, "Migration changed", http.StatusConflict)
			return
		}
		writeJSON(w, j.MigratingIDs)
	})
	mux.HandleFunc("POST /api/migrations/control", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Job, Action, Warning string }
		if decode(w, r, &body) {
			accepted(w, a.controlMigration(body.Job, body.Action, body.Warning))
		}
	})
	mux.HandleFunc("POST /api/migrations/discard", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Batch string }
		if !decode(w, r, &body) {
			return
		}
		if !a.gate.TryLock() {
			http.Error(w, "Another operation is running", http.StatusConflict)
			return
		}
		defer a.gate.Unlock()
		accepted(w, a.store.discardMigration(r.Context(), body.Batch, true))
	})
	mux.HandleFunc("GET /api/migrations/pending", func(w http.ResponseWriter, r *http.Request) {
		if a.cloudClient() == nil || !a.gate.TryLock() {
			writeJSON(w, []resumeBatch{})
			return
		}
		batches, err := a.store.pendingMigrations(r.Context())
		a.gate.Unlock()
		if err != nil {
			http.Error(w, "Cannot read unfinished migrations", http.StatusInternalServerError)
			return
		}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		for n := range batches {
			b := &batches[n]
			b.Count = len(b.Items)
			start := min(max(0, offset), b.Count)
			b.Items = b.Items[start:min(start+100, b.Count)]
		}
		writeJSON(w, batches)
	})
	mux.HandleFunc("POST /api/migrate", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			selectionRef
			Resume string   `json:"resume"`
			IDs    []string `json:"ids"`
		}
		if !decode(w, r, &body) {
			return
		}
		if body.Resume != "" && body.Token == "" && body.IDs == nil {
			accepted(w, a.migrate(nil, body.Resume))
			return
		}
		if !a.resolveSelection(w, &body.IDs, body.selectionRef, false) {
			return
		}
		if body.Token != "" {
			if body.Resume != "" || (len(body.IDs) > maxSelection && !body.Confirmed) {
				http.Error(w, "Confirm the migration", http.StatusBadRequest)
				return
			}
			accepted(w, a.Migrate(body.IDs))
			return
		}
		for _, id := range body.IDs {
			if _, err := a.store.Get(id); err != nil {
				http.Error(w, "Unknown media ID", http.StatusBadRequest)
				return
			}
		}
		accepted(w, a.migrate(body.IDs, body.Resume))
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
	return localHandler(mux, host)
}

func staticRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/pick-folder", folderPickerHandler(nativeFolder))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		name := "web/index.html"
		switch r.URL.Path {
		case "/":
		case "/app.js":
			name = "web/app.js"
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case "/clipboard.js":
			name = "web/clipboard.js"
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

func localHandler(mux *http.ServeMux, host string) http.Handler {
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
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "Cross-site requests are not allowed", http.StatusForbidden)
			return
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

// A single selection can include an entire page at the smallest thumbnail size.
const maxSelection = 640

func selection(w http.ResponseWriter, ids []string) bool {
	if len(ids) == 0 || len(ids) > maxSelection {
		http.Error(w, "Select 1–640 items", http.StatusBadRequest)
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

func (a *App) restoreSelection(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs     []string `json:"ids"`
		Trashed bool     `json:"trashed"`
	}
	if !decode(w, r, &body) || !selection(w, body.IDs) {
		return
	}
	items := make([]Item, 0, len(body.IDs))
	for _, id := range body.IDs {
		if r.Context().Err() != nil {
			return
		}
		item, _, err := a.galleryItem(id)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			http.Error(w, "Cannot read local catalog", http.StatusInternalServerError)
			return
		}
		if item.Trashed == body.Trashed {
			items = append(items, item)
		}
	}
	writeJSON(w, items)
}

func (a *App) list(w http.ResponseWriter, r *http.Request) {
	capture := r.Method == http.MethodPost
	if capture {
		if !a.gate.TryLock() {
			http.Error(w, "Another operation is running", http.StatusConflict)
			return
		}
		defer a.gate.Unlock()
	}
	query := r.URL.Query()
	q := strings.ToLower(query.Get("q"))
	offset, _ := strconv.Atoi(query.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	limit := 40
	if requested, err := strconv.Atoi(query.Get("limit")); err == nil && requested > 0 && requested <= maxSelection {
		limit = requested
	}
	var firstYear, lastYear int
	items := []Item{}
	tags := map[string]bool{}
	status := query.Get("status")
	source := query.Get("source")
	album := strings.ToLower(albumName(query.Get("album")))
	albums := make(map[string]string)
	positions := make(map[string]albumPosition)
	sortAlbum := slices.ContainsFunc(query["sort"], func(order string) bool { return order == "album" || strings.HasPrefix(order, "album:") })
	workspaceTotal, total, matched, migrated, dirty := 0, 0, 0, 0, 0
	clean, err := a.galleryItems(func(i Item) error {
		if err := r.Context().Err(); err != nil {
			return err
		}
		// Count each content hash once, including Trash and all sources.
		workspaceTotal++
		// Suggestions span the workspace, even when viewing one source.
		for _, tag := range i.Tags {
			tags[tag] = true
		}
		if source != "" && !sourceMatches(i, source) {
			return nil
		}
		total++
		if i.Migrated {
			migrated++
		}
		if i.Dirty {
			dirty++
		}
		if i.Trashed != (status == "trash") {
			return nil
		}
		switch status {
		case "unreviewed":
			if i.Ready {
				return nil
			}
		case "ready":
			if !i.Ready || i.Migrated {
				return nil
			}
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
		case "google-dates":
			if i.DateEdited || i.GoogleCorrection == nil || !i.GoogleCorrection.Equal(i.Date) {
				return nil
			}
		case "warnings":
			if len(i.Warnings) == 0 {
				return nil
			}
		case "error":
			if i.Error == "" {
				return nil
			}
		}
		// Populate choices before applying the album itself. Duplicate
		// membership can only be determined after grouping by content.
		if status != "duplicates" || sortAlbum {
			position := galleryAlbum(i, source, album, albums)
			if status != "duplicates" && album != "" && position.name == "" {
				return nil
			}
			if sortAlbum {
				positions[i.ID] = position
			}
		}
		if tag := query.Get("tag"); tag != "" && !slices.Contains(i.Tags, tag) {
			return nil
		}
		if cat := query.Get("category"); cat != "" && i.Category != cat {
			return nil
		}
		if q != "" {
			fields := []string{i.Name, i.Title, i.Description, strings.Join(i.Paths, " "), i.Category, strings.Join(i.Tags, " ")}
			if !strings.Contains(strings.ToLower(strings.Join(fields, " ")), q) {
				return nil
			}
		}
		// Keep the picker range stable while either date endpoint changes.
		if year := i.Date.Year(); year > 1 && year <= 9999 {
			if firstYear == 0 || year < firstYear {
				firstYear = year
			}
			lastYear = max(lastYear, year)
		}
		date := i.Date.Format("2006-01-02")
		if after := query.Get("after"); after != "" && date < after {
			return nil
		}
		if before := query.Get("before"); before != "" && date > before {
			return nil
		}
		items = append(items, i)
		matched++
		return nil
	})
	if err != nil {
		http.Error(w, "Cannot read local catalog", http.StatusInternalServerError)
		return
	}
	orders := query["sort"]
	if len(orders) == 0 {
		orders = []string{"timestamp:desc"}
	}
	slices.SortStableFunc(items, func(a, b Item) int {
		for _, order := range orders {
			parts := strings.SplitN(order, ":", 2)
			var c int
			switch parts[0] {
			case "album":
				c = compareAlbum(positions[a.ID], positions[b.ID])
			case "category":
				c = strings.Compare(a.Category, b.Category)
			case "mediaType":
				c = cmp.Compare(boolInt(isVideo(a.Name)), boolInt(isVideo(b.Name)))
			case "migration":
				c = cmp.Compare(boolInt(a.Ready), boolInt(b.Ready))
				if c == 0 {
					c = cmp.Compare(boolInt(a.Migrated), boolInt(b.Migrated))
				}
			case "size":
				c = cmp.Compare(a.Size, b.Size)
			case "timestamp":
				c = a.Date.Compare(b.Date)
			case "title":
				c = strings.Compare(a.Title, b.Title)
			}
			if len(parts) == 2 && parts[1] == "desc" {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return strings.Compare(a.ID, b.ID)
	})
	cs := []string{}
	if !clean {
		var vocabErr error
		cs, vocabErr = a.store.SavedCategories()
		if vocabErr != nil {
			http.Error(w, "Cannot read saved labels", http.StatusInternalServerError)
			return
		}
	}
	var payloads map[string]string
	if status == "duplicates" {
		payloads = make(map[string]string, len(items))
		var report func(scanProgress) error
		if !capture && query.Get("progress") == "1" {
			report = streamScan(w)
		}
		items, err = a.duplicateGroups(r.Context(), items, payloads, report)
		if err != nil {
			const msg = "Duplicate scan interrupted. Check that the workspace is writable and has free space."
			if report == nil {
				http.Error(w, msg, http.StatusInternalServerError)
			} else if r.Context().Err() == nil {
				writeJSON(w, map[string]string{"error": msg})
			}
			return
		}
		clear(albums)
		items = duplicateAlbums(items, payloads, source, album, albums)
		matched = len(items)
	}
	var matchedBytes int64
	for _, item := range items {
		matchedBytes += item.Size
	}
	if capture {
		writeJSON(w, a.selections.capture(items))
		return
	}
	if offset > len(items) {
		offset = len(items)
	}
	end := min(offset+limit, len(items))
	items = items[offset:end]
	ts := make([]string, 0, len(tags))
	for t := range tags {
		ts = append(ts, t)
	}
	slices.Sort(ts)
	var duplicateHashes map[string]string
	if status == "duplicates" {
		duplicateHashes = make(map[string]string, len(items))
		for _, item := range items {
			duplicateHashes[item.ID] = payloads[item.ID]
		}
	}
	albumNames := make([]string, 0, len(albums))
	for _, name := range albums {
		albumNames = append(albumNames, name)
	}
	slices.SortFunc(albumNames, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	writeJSON(w, map[string]any{"albums": albumNames, "duplicateHashes": duplicateHashes, "cleanImport": clean, "changes": a.changes.options(), "items": items, "tags": ts, "categories": cs, "workspaceTotal": workspaceTotal, "total": total, "matched": matched, "matchedBytes": matchedBytes, "firstYear": firstYear, "lastYear": lastYear, "migrated": migrated, "dirty": dirty, "offset": offset, "limit": limit})
}

func isVideo(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4", ".mov", ".avi", ".mkv":
		return true
	default:
		return false
	}
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (a *App) preview(w http.ResponseWriter, r *http.Request) {
	item, stage, err := a.galleryItem(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mediaType(item.Name))
	for _, path := range item.Paths {
		f, e := a.root.Open(filepath.Join(stage, path))
		if e != nil {
			continue
		}
		info, e := f.Stat()
		if e != nil || !info.Mode().IsRegular() {
			_ = f.Close()
			continue
		}
		name := media.ImageName(item.Name, io.NewSectionReader(f, 0, 12))
		if !previewImage(w, r, name, f, info.Size()) {
			http.ServeContent(w, r, name, info.ModTime(), f)
		}
		_ = f.Close()
		return
	}
	cloud := a.cloudClient()
	if cloud == nil || !item.Migrated {
		http.Error(w, "Local media unavailable; refresh cloud to check its remote copy", http.StatusNotFound)
		return
	}
	byteRange := r.Header.Get("Range")
	if strings.EqualFold(filepath.Ext(item.Name), ".heic") {
		byteRange = ""
	}
	out, err := cloud.Read(r.Context(), item.Asset, byteRange)
	if err != nil {
		http.Error(w, "Cloud media unavailable", http.StatusBadGateway)
		return
	}
	defer func() { _ = out.Body.Close() }()
	var body io.Reader = out.Body
	if out.Range == "" {
		buffered := bufio.NewReader(body)
		header, _ := buffered.Peek(12)
		if previewImage(w, r, media.ImageName(item.Name, bytes.NewReader(header)), buffered, out.Length) {
			return
		}
		body = buffered
	}
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.FormatInt(out.Length, 10))
	if out.Range != "" {
		w.Header().Set("Content-Range", out.Range)
		w.WriteHeader(206)
	}
	_, _ = io.Copy(w, body)
}
