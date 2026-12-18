package catalog

import (
	"context"
	"path/filepath"
	"slices"

	"github.com/briandeitte/photo-copy/internal/media"
)

// Group before pagination. The selected gallery sort breaks ties within a hash.
func (a *App) duplicateGroups(ctx context.Context, items []Item) ([]Item, error) {
	groups := make(map[string][]int)
	var hashes []string
	for i, item := range items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		key := a.contentHash(ctx, item)
		if key == "" {
			continue
		}
		groups[key] = append(groups[key], i)
		if len(groups[key]) == 2 {
			hashes = append(hashes, key)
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
