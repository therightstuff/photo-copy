package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/briandeitte/photo-copy/internal/media"
)

// The browser opts into newline-delimited progress records followed by
// the usual gallery response. Other callers still receive a single object.
type scanProgress struct {
	Checked int    `json:"checked"`
	Total   int    `json:"total"`
	Skipped int    `json:"skipped"`
	Groups  int    `json:"groups"`
	File    string `json:"file"`
}

func streamScan(w http.ResponseWriter) func(scanProgress) error {
	w.Header().Set("Content-Type", "application/x-ndjson")
	encoder := json.NewEncoder(w)
	controller := http.NewResponseController(w)
	var last time.Time
	return func(progress scanProgress) error {
		if progress.Checked != progress.Total && time.Since(last) < 250*time.Millisecond {
			return nil
		}
		if err := encoder.Encode(map[string]scanProgress{"progress": progress}); err != nil {
			return err
		}
		last = time.Now()
		return controller.Flush()
	}
}

// Group before pagination. The selected gallery sort breaks ties within a hash.
func (a *App) duplicateGroups(ctx context.Context, items []Item, report func(scanProgress) error) ([]Item, error) {
	groups := make(map[string][]int)
	var hashes []string
	progress := scanProgress{Total: len(items)}
	for i, item := range items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if report != nil {
			progress.Checked, progress.Groups, progress.File = i, len(hashes), item.Name
			if err := report(progress); err != nil {
				return nil, err
			}
		}
		key := a.contentHash(ctx, item)
		if key == "" {
			progress.Skipped++
			continue
		}
		groups[key] = append(groups[key], i)
		if len(groups[key]) == 2 {
			hashes = append(hashes, key)
		}
	}
	if report != nil {
		progress.Checked, progress.Groups, progress.File = len(items), len(hashes), ""
		if err := report(progress); err != nil {
			return nil, err
		}
	}
	slices.Sort(hashes)
	result := []Item{}
	for _, key := range hashes {
		for _, i := range groups[key] {
			result = append(result, items[i])
		}
	}
	return result, ctx.Err()
}

func (a *App) contentHash(ctx context.Context, item Item) string {
	if key, ok := a.payloads.Load(item.ID); ok {
		return key.(string)
	}
	if len(item.Paths) == 0 {
		return ""
	}
	// During import the gallery can include files in the staging directory.
	a.previewMu.RLock()
	var stage string
	if p := a.importing; p != nil && p.items[item.ID] != nil {
		stage = p.stage
	}
	a.previewMu.RUnlock()
	for _, path := range item.Paths {
		if ctx.Err() != nil {
			return ""
		}
		f, err := a.root.Open(filepath.Join(stage, path))
		if err != nil {
			continue
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() != item.Size {
			_ = f.Close()
			continue
		}
		key, readErr := media.PayloadHash(ctx, f, info.Size())
		if err := f.Close(); err != nil || readErr != nil {
			continue
		}
		a.payloads.Store(item.ID, key)
		return key
	}
	return ""
}
