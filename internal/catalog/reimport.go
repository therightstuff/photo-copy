package catalog

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/briandeitte/photo-copy/internal/google"
)

// ReimportSource repairs eligible dates for the selected Takeout source.
func (a *App) ReimportSource() error {
	return a.start("Re-import dates", func(ctx context.Context) error {
		source, err := a.selectedSource()
		if err != nil {
			return err
		}
		return a.reimportDates(ctx, source)
	})
}

func (a *App) reimportDates(ctx context.Context, source TakeoutSource) error {
	items := make(map[string]Item)
	sizes := make(map[uint64]bool)
	if err := a.store.Each(func(item Item) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !item.DateEdited && !item.Conflict && item.Size > 0 && a.matchesImportedDate(item, source) {
			items[item.ID] = item
			sizes[uint64(item.Size)] = true
		}
		return nil
	}); err != nil {
		return err
	}
	log := a.activityLogger()
	dates := make(map[string]time.Time)
	ambiguous := make(map[string]bool)
	if len(items) > 0 {
		log.Info("[catalog] Checking ZIP dates in %s", source.Name)
		err := google.ScanTakeoutDateFallbacks(ctx, source.Path, log, a.progress, func(f *zip.File, date time.Time) error {
			if !sizes[f.UncompressedSize64] {
				return nil
			}
			reader, err := f.Open()
			if err != nil {
				return err
			}
			id, _, readErr := hashReader(ctx, reader)
			if err := errors.Join(readErr, reader.Close()); err != nil {
				return fmt.Errorf("reading %s: %w", f.Name, err)
			}
			if _, ok := items[id]; !ok {
				return nil
			}
			if previous, exists := dates[id]; exists && !previous.Equal(date) {
				ambiguous[id] = true
			}
			dates[id] = date
			return nil
		})
		if err != nil {
			return err
		}
	}

	var changes []Item
	for id, date := range dates {
		item := items[id]
		if ambiguous[id] || item.Date.Equal(date) {
			continue
		}
		item.Date = date
		item.Dirty = true
		item.Edited = true
		item.Revision = revision()
		changes = append(changes, item)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(changes) > 0 {
		if err := a.store.PutMany(changes); err != nil {
			return err
		}
	}
	detail := fmt.Sprintf("%d dates corrected", len(changes))
	if len(ambiguous) > 0 {
		detail += fmt.Sprintf(" · %d skipped with conflicting ZIP dates", len(ambiguous))
	}
	log.Info("[catalog] %s", detail)
	a.jobMu.Lock()
	a.job.Detail = detail
	a.jobMu.Unlock()
	return nil
}

func (a *App) matchesImportedDate(item Item, source TakeoutSource) bool {
	prefix := "sources/" + source.ID + "/"
	return slices.ContainsFunc(item.Paths, func(path string) bool {
		if !strings.HasPrefix(filepath.ToSlash(path), prefix) {
			return false
		}
		// Legacy date edits changed the catalog date without touching the media file.
		info, err := a.root.Stat(path)
		return err == nil && info.Mode().IsRegular() && info.ModTime().Equal(item.Date)
	})
}
