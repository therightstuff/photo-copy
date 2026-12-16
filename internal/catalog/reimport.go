package catalog

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/briandeitte/photo-copy/internal/google"
	"github.com/briandeitte/photo-copy/internal/jpegmeta"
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
	fromFileTime := make(map[string]bool)
	fingerprints := make(map[string]string)
	if err := a.store.Each(func(item Item) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if item.DateEdited || item.Conflict || item.Size <= 0 {
			return nil
		}
		if path, matches := a.importedDatePath(item, source); path != "" {
			items[item.ID] = item
			sizes[uint64(item.Size)] = true
			fromFileTime[item.ID] = matches
			if isJPEG(path) {
				if fingerprint := a.importedJPEGFingerprint(ctx, item.ID, path); fingerprint != "" {
					if _, exists := fingerprints[fingerprint]; exists {
						fingerprints[fingerprint] = ""
					} else {
						fingerprints[fingerprint] = item.ID
					}
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	log := a.activityLogger()
	dates := make(map[string]google.TakeoutDate)
	ambiguous := make(map[string]bool)
	if len(items) > 0 {
		log.Info("[catalog] Checking capture dates in %s", source.Name)
		err := google.ScanTakeoutDates(ctx, source.Path, log, a.progress, func(f *zip.File, date google.TakeoutDate) error {
			if !sizes[f.UncompressedSize64] && (!isJPEG(f.Name) || len(fingerprints) == 0) {
				return nil
			}
			id, err := matchReimportEntry(ctx, f, items, fingerprints)
			if err != nil {
				return err
			}
			if id == "" {
				return nil
			}
			// A previous repair could have saved a ZIP date without changing the file.
			if f.ModifiedDate != 0 && items[id].Date.Equal(f.Modified) {
				fromFileTime[id] = true
			}
			previous := dates[id]
			if date.Source > previous.Source {
				dates[id] = date
				delete(ambiguous, id)
			} else if date.Source == previous.Source && !previous.Time.Equal(date.Time) {
				ambiguous[id] = true
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	var changes []Item
	for id, date := range dates {
		item := items[id]
		if !fromFileTime[id] || ambiguous[id] || item.Date.Equal(date.Time) {
			continue
		}
		item.Date = date.Time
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
		detail += fmt.Sprintf(" · %d skipped with conflicting dates", len(ambiguous))
	}
	log.Info("[catalog] %s", detail)
	a.jobMu.Lock()
	a.job.Detail = detail
	a.jobMu.Unlock()
	return nil
}

func (a *App) importedDatePath(item Item, source TakeoutSource) (string, bool) {
	prefix := "sources/" + source.ID + "/"
	var candidate string
	for _, path := range item.Paths {
		if !strings.HasPrefix(filepath.ToSlash(path), prefix) {
			continue
		}
		// Legacy date edits changed the catalog date without touching the media file.
		info, err := a.root.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.ModTime().Equal(item.Date) {
			return path, true
		}
		candidate = path
	}
	return candidate, false
}

func isJPEG(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".jpg" || ext == ".jpeg"
}

func (a *App) importedJPEGFingerprint(ctx context.Context, id, path string) string {
	file, err := a.root.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()
	h := sha256.New()
	fingerprint, err := jpegmeta.FingerprintWithoutXMP(ctx, io.TeeReader(file, h))
	if err != nil || hex.EncodeToString(h.Sum(nil)) != id {
		return ""
	}
	return fingerprint
}

func matchReimportEntry(ctx context.Context, f *zip.File, items map[string]Item, fingerprints map[string]string) (string, error) {
	reader, err := f.Open()
	if err != nil {
		return "", err
	}
	id, _, readErr := hashReader(ctx, reader)
	if err := errors.Join(readErr, reader.Close()); err != nil {
		return "", fmt.Errorf("reading %s: %w", f.Name, err)
	}
	if _, ok := items[id]; ok {
		return id, nil
	}
	if !isJPEG(f.Name) || len(fingerprints) == 0 {
		return "", nil
	}

	// The old importer could rewrite XMP even when its sidecar had no useful date.
	reader, err = f.Open()
	if err != nil {
		return "", err
	}
	fingerprint, fingerprintErr := jpegmeta.FingerprintWithoutXMP(ctx, reader)
	if err := reader.Close(); err != nil {
		return "", err
	}
	if fingerprintErr != nil {
		return "", ctx.Err()
	}
	id = fingerprints[fingerprint]
	if id != "" && !strings.EqualFold(items[id].Name, filepath.Base(f.Name)) {
		// The weaker fingerprint deliberately omits XMP. Also require the
		// filename so a different export of the same image cannot supply a date.
		return "", nil
	}
	return id, nil
}
