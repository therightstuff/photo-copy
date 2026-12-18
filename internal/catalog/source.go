package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/briandeitte/photo-copy/internal/google"
	bolt "go.etcd.io/bbolt"
)

// TakeoutSource names one export directory. IDs keep extraction paths stable when renamed.
type TakeoutSource struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

// SourceSettings remembers this workspace's exports and currently selected source.
type SourceSettings struct {
	Sources []TakeoutSource `json:"sources"`
	Active  string          `json:"active"`
}

// Sources returns remembered source configuration without requiring exports to be mounted.
func (s *Store) Sources() (SourceSettings, error) {
	settings := SourceSettings{Sources: []TakeoutSource{}}
	err := s.db.View(func(tx *bolt.Tx) error {
		data := tx.Bucket([]byte("meta")).Get([]byte("takeout-sources"))
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, &settings)
	})
	return settings, err
}

func (s *Store) saveSources(settings SourceSettings) error {
	data, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		meta := tx.Bucket([]byte("meta"))
		for _, source := range settings.Sources {
			if source.ID == settings.Active {
				if err := meta.Put([]byte("takeout-directory"), []byte(source.Path)); err != nil {
					return err
				}
			}
		}
		return meta.Put([]byte("takeout-sources"), data)
	})
}

func (a *App) validateSource(name, path string) (TakeoutSource, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 || strings.ContainsAny(name, "\r\n") {
		return TakeoutSource{}, fmt.Errorf("source name must be 1–100 bytes without newlines")
	}
	if strings.TrimSpace(path) == "" {
		return TakeoutSource{}, fmt.Errorf("takeout directory is required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return TakeoutSource{}, err
	}
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return TakeoutSource{}, fmt.Errorf("open Takeout directory: %w", err)
	}
	workspace, err := filepath.EvalSymlinks(a.opts.Workspace)
	if err != nil {
		return TakeoutSource{}, err
	}
	workspace, err = filepath.Abs(workspace)
	if err != nil {
		return TakeoutSource{}, err
	}
	if rel, e := filepath.Rel(workspace, absolute); e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return TakeoutSource{}, fmt.Errorf("choose a Takeout directory outside the workspace; the workspace holds extracted media and migration progress")
	}
	entries, err := os.ReadDir(absolute)
	if err != nil {
		return TakeoutSource{}, fmt.Errorf("read Takeout directory: %w", err)
	}
	hasZIP := false
	for _, entry := range entries {
		if !entry.IsDir() && strings.EqualFold(filepath.Ext(entry.Name()), ".zip") {
			hasZIP = true
			break
		}
	}
	if !hasZIP {
		return TakeoutSource{}, fmt.Errorf("takeout directory must contain ZIP parts directly; choose the directory holding all parts of one Google account's export")
	}
	return TakeoutSource{ID: revision(), Name: name, Path: absolute}, nil
}

// ConfigureSource adds or renames an export and selects it without importing or changing cloud state.
func (a *App) ConfigureSource(name, path string) (SourceSettings, error) {
	if !a.gate.TryLock() {
		return SourceSettings{}, fmt.Errorf("another operation is running")
	}
	defer a.gate.Unlock()
	return a.configureSource(name, path)
}
func (a *App) configureSource(name, path string) (SourceSettings, error) {
	source, err := a.validateSource(name, path)
	if err != nil {
		return SourceSettings{}, err
	}
	settings, err := a.store.Sources()
	if err != nil {
		return settings, err
	}
	found := false
	for n, old := range settings.Sources {
		if old.Path == source.Path {
			source.ID = old.ID
			settings.Sources[n] = source
			found = true
			break
		}
	}
	if !found {
		settings.Sources = append(settings.Sources, source)
	}
	settings.Active = source.ID
	return settings, a.store.saveSources(settings)
}

// SelectSource remembers an existing export, even when its disk is temporarily disconnected.
func (a *App) SelectSource(id string) (SourceSettings, error) {
	if !a.gate.TryLock() {
		return SourceSettings{}, fmt.Errorf("another operation is running")
	}
	defer a.gate.Unlock()
	settings, err := a.store.Sources()
	if err != nil {
		return settings, err
	}
	if !slices.ContainsFunc(settings.Sources, func(s TakeoutSource) bool { return s.ID == id }) {
		return settings, fmt.Errorf("unknown Takeout source")
	}
	settings.Active = id
	return settings, a.store.saveSources(settings)
}

// ImportSource imports a snapshot of the selected export into its own resumable extraction directory.
func (a *App) ImportSource() error {
	return a.startCatalogJob("Import Takeout", func(ctx context.Context) error {
		source, err := a.selectedSource()
		if err != nil {
			return err
		}
		return a.importSource(ctx, source)
	})
}

func (a *App) selectedSource() (TakeoutSource, error) {
	settings, err := a.store.Sources()
	if err != nil {
		return TakeoutSource{}, err
	}
	for _, source := range settings.Sources {
		if source.ID == settings.Active {
			return source, nil
		}
	}
	return TakeoutSource{}, fmt.Errorf("configure and select a Takeout source first")
}

func (a *App) importSource(ctx context.Context, source TakeoutSource) error {
	// Each export owns its import log and filenames; accounts can contain identical paths with different bytes.
	relative := filepath.Join("sources", source.ID)
	if err := a.root.MkdirAll(relative, 0700); err != nil {
		return err
	}
	root, err := a.root.OpenRoot(relative)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	log := a.activityLogger()
	log.Info("[catalog] Scanning %s", source.Name)
	result, importErr := google.ImportTakeout(ctx, source.Path, root.Name(), log, false, google.WithExtractionPhase(), google.WithImportProgress(a.progress))
	a.setPhase("Registering media in the workspace")
	a.jobMu.Lock()
	a.job.Warnings = len(result.Warnings)
	a.job.Detail = fmt.Sprintf("%d extracted · %d skipped · %d failed", result.Succeeded, result.Skipped, result.Failed)
	a.jobMu.Unlock()
	warnings := make(map[string][]string)
	for _, warning := range result.Warnings {
		path := filepath.ToSlash(filepath.Join(relative, warning.File))
		warnings[path] = append(warnings[path], source.Name+" / "+filepath.ToSlash(warning.File)+" — "+warning.Message)
	}
	if err := a.store.queueWarnings(warnings); err != nil {
		return fmt.Errorf("saving import warnings: %w", err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := a.discover(ctx); err != nil {
		return err
	}
	if importErr != nil {
		return importErr
	}
	if result.Failed > 0 {
		return fmt.Errorf("%d files could not be imported. Review the activity log and retry", result.Failed)
	}
	if err := a.reimportDates(ctx, source); err != nil {
		return err
	}
	// Completed resumable imports report extraction totals, including skips.
	a.jobMu.Lock()
	a.job.Phase = ""
	a.job.Done, a.job.Total = result.Succeeded+result.Skipped+result.Failed, result.Expected
	a.jobMu.Unlock()
	return nil
}

func sourceMatches(item Item, id string) bool {
	prefix := "sources/" + id + "/"
	return slices.ContainsFunc(item.Paths, func(path string) bool { return strings.HasPrefix(filepath.ToSlash(path), prefix) })
}

func (a *App) sourceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sources", func(w http.ResponseWriter, _ *http.Request) {
		settings, err := a.store.Sources()
		if err != nil {
			http.Error(w, "Cannot read Takeout sources", http.StatusInternalServerError)
			return
		}
		writeJSON(w, settings)
	})
	mux.HandleFunc("POST /api/sources", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
			Path string `json:"path"`
		}
		if !decode(w, r, &body) {
			return
		}
		settings, err := a.ConfigureSource(body.Name, body.Path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, settings)
	})
	mux.HandleFunc("POST /api/sources/select", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
		}
		if !decode(w, r, &body) {
			return
		}
		settings, err := a.SelectSource(body.ID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, settings)
	})
}
