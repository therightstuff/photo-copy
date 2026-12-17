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
	"slices"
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
		return a.recoverDates(ctx, source, "", nil, true)
	})
}

func (a *App) reimportDates(ctx context.Context, source TakeoutSource) error {
	return a.recoverDates(ctx, source, "", nil, false)
}

// Staged imports repair both the catalog and file times before publication.
// Standalone legacy repairs remain catalog-only.
func (a *App) recoverDates(ctx context.Context, source TakeoutSource, stage string, staged map[string]Item, allowZIP bool) error {
	each := a.store.Each
	if staged != nil {
		each = func(fn func(Item) error) error {
			for _, item := range staged {
				if err := fn(item); err != nil {
					return err
				}
			}
			return nil
		}
	}
	items := make(map[string]Item)
	sizes := make(map[uint64]bool)
	fromFileTime := make(map[string]bool)
	fingerprints := make(map[string]string)
	jpegPaths := make(map[string]reimportJPEGPath)
	sourcePrefix := "sources/" + source.ID + "/"
	if err := each(func(item Item) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if item.DateEdited || item.Conflict || item.Size <= 0 {
			return nil
		}
		if path, matches := a.importedDatePath(item, source, stage); path != "" {
			items[item.ID] = item
			sizes[uint64(item.Size)] = true
			fromFileTime[item.ID] = matches
			if isJPEG(path) {
				if fingerprint := a.importedJPEGFingerprint(ctx, item.ID, path); fingerprint != "" {
					for _, itemPath := range item.Paths {
						if relative, ok := strings.CutPrefix(filepath.ToSlash(itemPath), sourcePrefix); ok {
							jpegPaths[relative] = reimportJPEGPath{id: item.ID, fingerprint: fingerprint}
						}
					}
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
		err := google.ScanTakeoutDates(ctx, source.Path, log, a.progress, func(f *zip.File, relativePath string, date google.TakeoutDate) error {
			// ZIP times must never undo an embedded video, filename or upload date.
			if date.Source == google.TakeoutZIPDate && !allowZIP {
				return nil
			}
			if !sizes[f.UncompressedSize64] && (!isJPEG(f.Name) || len(fingerprints) == 0) {
				return nil
			}
			ids, err := matchReimportEntry(ctx, f, items, fingerprints, jpegPaths[filepath.ToSlash(relativePath)])
			if err != nil {
				return err
			}
			for _, id := range ids {
				if id == "" {
					continue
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
		if ambiguous[id] && staged != nil {
			item.Warnings = append(item.Warnings, "Conflicting capture dates for matching copies. Check the date.")
			staged[id] = item
		}
		if !fromFileTime[id] || ambiguous[id] {
			continue
		}
		if staged != nil {
			for _, path := range item.Paths {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := a.root.Chtimes(filepath.Join(stage, path), date.Time, date.Time); err != nil {
					return err
				}
			}
			item.Warnings = slices.DeleteFunc(item.Warnings, unverifiedDate)
			staged[id] = item
		}
		if item.Date.Equal(date.Time) {
			continue
		}
		item.Date = date.Time
		if staged != nil {
			staged[id] = item
		}
		item.Dirty = true
		item.Edited = true
		item.Revision = revision()
		changes = append(changes, item)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if staged == nil && len(changes) > 0 {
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
	if a.job.Detail == "" {
		a.job.Detail = detail
	} else {
		a.job.Detail += " · " + detail
	}
	a.jobMu.Unlock()
	return nil
}

func (a *App) importedDatePath(item Item, source TakeoutSource, stage string) (string, bool) {
	prefix := "sources/" + source.ID + "/"
	var candidate string
	for _, path := range item.Paths {
		if !strings.HasPrefix(filepath.ToSlash(path), prefix) {
			continue
		}
		// Legacy date edits changed the catalog date without touching the media file.
		path = filepath.Join(stage, path)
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

func unverifiedDate(w string) bool { return strings.HasSuffix(w, google.UnverifiedDate) }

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

type reimportJPEGPath struct {
	id          string
	fingerprint string
}

func matchReimportEntry(ctx context.Context, f *zip.File, items map[string]Item, fingerprints map[string]string, atPath reimportJPEGPath) ([2]string, error) {
	var matches [2]string
	reader, err := f.Open()
	if err != nil {
		return matches, err
	}
	id, _, readErr := hashReader(ctx, reader)
	if err := errors.Join(readErr, reader.Close()); err != nil {
		return matches, fmt.Errorf("reading %s: %w", f.Name, err)
	}
	if _, ok := items[id]; ok {
		matches[0] = id
	}
	if !isJPEG(f.Name) || len(fingerprints) == 0 || (matches[0] != "" && (atPath.id == "" || atPath.id == id)) {
		return matches, nil
	}

	reader, err = f.Open()
	if err != nil {
		return matches, err
	}
	fingerprint, fingerprintErr := jpegmeta.FingerprintWithoutXMP(ctx, reader)
	if err := reader.Close(); err != nil {
		return matches, err
	}
	if fingerprintErr != nil {
		return matches, ctx.Err()
	}
	// An exact match can coexist with a derivative that the old importer rewrote
	// at this extraction path. The path and non-XMP bytes must both match.
	if atPath.id != id && atPath.fingerprint == fingerprint {
		matches[1] = atPath.id
	} else if matches[0] == "" {
		id := fingerprints[fingerprint]
		if id != "" && strings.EqualFold(items[id].Name, filepath.Base(f.Name)) {
			matches[0] = id
		}
	}
	return matches, nil
}
