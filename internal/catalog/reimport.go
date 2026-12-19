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
	"time"

	"github.com/briandeitte/photo-copy/internal/google"
	"github.com/briandeitte/photo-copy/internal/jpegmeta"
)

// ReimportSource repairs eligible dates for the selected Takeout source.
func (a *App) ReimportSource() error {
	return a.startCatalogJob("Re-import dates", func(ctx context.Context) error {
		source, err := a.selectedSource()
		if err != nil {
			return err
		}
		return a.recoverDates(ctx, source, "", nil, legacyRepair)
	})
}

func (a *App) reimportDates(ctx context.Context, source TakeoutSource) error {
	return a.recoverDates(ctx, source, "", nil, importRecovery)
}

type recoveryMode int

const (
	importRecovery recoveryMode = iota
	legacyRepair
	repairJPEGs
	googleDates
)

func (a *App) updatePhotoDates(sourceID string, mode recoveryMode) error {
	return a.startCatalogJob("Update photo dates", func(ctx context.Context) error {
		source, err := a.selectedSource()
		if err != nil {
			return err
		}
		if source.ID != sourceID {
			return fmt.Errorf("selected source changed")
		}
		return a.recoverDates(ctx, source, "", nil, mode)
	})
}

// Staged imports repair both the catalog and file times before publication.
// Standalone legacy repairs remain catalog-only.
func (a *App) recoverDates(ctx context.Context, source TakeoutSource, stage string, staged map[string]Item, mode recoveryMode) error {
	a.setPhase("Preparing date matches")
	// Activity pages write to the store. Release the read transaction
	// before processing files so a page flush cannot block on this reader.
	candidates := staged
	if staged == nil {
		candidates = make(map[string]Item)
		if err := a.store.Each(func(item Item) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if sourceMatches(item, source.ID) {
				candidates[item.ID] = item
			}
			return nil
		}); err != nil {
			return err
		}
	}
	items := make(map[string]Item)
	pixels := make(jpegmeta.PixelIndex)
	sizes := make(map[uint64]bool)
	fromFileTime := make(map[string]bool)
	fingerprints := make(map[string]string)
	verifiedJPEGs := make(map[string]string)
	jpegPaths := make(map[string]reimportJPEGPath)
	sourcePrefix := "sources/" + source.ID + "/"
	prepare := func(item Item) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if item.DateEdited || item.Conflict || item.Size <= 0 {
			return nil
		}

		if path, matches := a.importedDatePath(item, source, stage); path != "" {
			unverified := matches && isJPEG(path) && slices.ContainsFunc(item.Warnings, unverifiedDate)
			if mode == repairJPEGs && (!matches || !isJPEG(path)) {
				return nil
			}
			if unverified && mode != googleDates {
				file, err := a.root.Open(path)
				if err != nil {
					return err
				}
				pixels.Add(ctx, file, item.ID)
				if err := file.Close(); err != nil {
					return err
				}
			}
			items[item.ID] = item
			sizes[uint64(item.Size)] = true
			// Catalog-only corrections leave the original file time intact.
			fromFileTime[item.ID] = matches || (mode == googleDates && item.GoogleCorrection != nil && item.GoogleCorrection.Equal(item.Date))
			if isJPEG(path) {
				if fingerprint := a.importedJPEGFingerprint(ctx, item.ID, path); fingerprint != "" {
					if mode != googleDates {
						verifiedJPEGs[item.ID] = path
					}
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
	}
	log := a.activityLogger()
	preparing := log.Batch("[catalog] Preparing date matches", len(candidates))
	for _, item := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		preparing.Begin(item.Name)
		err := prepare(item)
		if _, ok := items[item.ID]; !ok && err == nil {
			preparing.Skip()
		} else {
			preparing.End(err)
		}
		if err != nil {
			return err
		}
	}
	dates := make(map[string]google.TakeoutDate)
	ambiguous := make(map[string]bool)
	if len(items) > 0 {
		a.setPhase("Checking capture dates")
		err := google.ScanTakeoutDates(ctx, source.Path, log, a.progress, func(f *zip.File, relativePath string, date google.TakeoutDate) error {
			// The explicit Google update only applies matched sidecars.
			if mode == googleDates && date.Source != google.TakeoutSidecarDate {
				return nil
			}
			// ZIP times must never undo an embedded video, filename or upload date.
			if date.Source == google.TakeoutZIPDate && mode != legacyRepair {
				return nil
			}
			var ids []string
			if sizes[f.UncompressedSize64] || isJPEG(f.Name) && len(fingerprints) > 0 {
				matches, err := matchReimportEntry(ctx, f, items, fingerprints, jpegPaths[filepath.ToSlash(relativePath)])
				if err != nil {
					return err
				}
				ids = append(ids, matches[:]...)
			}
			// Album placeholders may be baseline JPEGs while their dated originals
			// are progressive. Neither the file hash nor stripping XMP matches those.
			if len(pixels) > 0 && isJPEG(f.Name) && date.Source != google.TakeoutZIPDate {
				r, err := f.Open()
				if err != nil {
					return err
				}
				ids = append(ids, pixels.Match(ctx, r)...)
				if err := r.Close(); err != nil {
					return err
				}
			}
			for _, id := range ids {
				if id == "" {
					continue
				}
				// A previous repair could have saved a ZIP date without changing the file.
				if f.ModifiedDate != 0 && items[id].Date.Equal(f.Modified) {
					fromFileTime[id] = true
				}
				recordDate(dates, ambiguous, id, date)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	// Only infer dates for recognized archive entries or previously flagged
	// fallbacks. Other files may have been added to the workspace by hand.
	for id := range verifiedJPEGs {
		if dates[id].Time.IsZero() && !slices.ContainsFunc(items[id].Warnings, unverifiedDate) {
			delete(verifiedJPEGs, id)
		}
	}
	a.setPhase("Checking matching photos")
	if err := a.matchUploadCopies(ctx, filepath.Join(stage, sourcePrefix), verifiedJPEGs, dates, ambiguous); err != nil {
		return err
	}
	a.setPhase("Applying capture dates")
	var changes []Item
	total := len(dates)
	a.progress(0, total)
	log.Info("[catalog] Checking %d date matches and saving corrections", total)
	applying := log.Batch("[catalog] Applying capture dates", total)
	apply := func(id string, date google.TakeoutDate) error {
		item := items[id]
		if ambiguous[id] && staged != nil {
			item.Warnings = append(item.Warnings, conflictingDate)
			staged[id] = item
		}
		if !fromFileTime[id] || ambiguous[id] {
			return nil
		}
		// A fallback from the archive must not undo an earlier repair.
		if mode == repairJPEGs && date.Source == google.TakeoutUploadDate && !slices.ContainsFunc(item.Warnings, unverifiedDate) {
			return nil
		}
		if date.Source == google.TakeoutSidecarDate {
			item.GoogleCorrection = &date.Time
		}
		if staged != nil {
			for _, path := range item.Paths {
				if !strings.HasPrefix(filepath.ToSlash(path), sourcePrefix) {
					continue
				}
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
		if item.Date.Equal(date.Time) && (mode != repairJPEGs || !slices.ContainsFunc(item.Warnings, unverifiedDate)) {
			return nil
		}
		item.Date = date.Time
		if staged != nil {
			staged[id] = item
		}
		item.Dirty = true
		item.Edited = true
		item.Revision = revision()
		if mode == googleDates || mode == repairJPEGs {
			item.Warnings = slices.DeleteFunc(item.Warnings, unverifiedDate)
		}
		if mode == repairJPEGs {
			if err := a.saveRecoveredJPEG(ctx, sourcePrefix, item); err != nil {
				return err
			}
		}
		changes = append(changes, item)
		return nil
	}
	for id, date := range dates {
		if err := ctx.Err(); err != nil {
			return err
		}
		applying.Begin(items[id].Name)
		before := len(changes)
		err := apply(id, date)
		if ambiguous[id] {
			applying.Warnings++
		}
		if err == nil && len(changes) == before {
			applying.Skip()
		} else {
			applying.End(err)
		}
		if err != nil {
			return err
		}
	}
	if total > 0 {
		log.Info("[catalog] Applying capture dates: %d/%d matches checked, corrections: %d", applying.Done(), total, len(changes))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if staged == nil && mode != repairJPEGs && len(changes) > 0 {
		a.setPhase("Saving corrected dates")
		if err := a.store.PutMany(changes); err != nil {
			return err
		}
	}
	detail := fmt.Sprintf("%d dates corrected", len(changes))
	if mode == repairJPEGs {
		unresolved := 0
		for id, item := range items {
			if slices.ContainsFunc(item.Warnings, unverifiedDate) && (dates[id].Time.IsZero() || ambiguous[id]) {
				unresolved++
			}
		}
		detail += fmt.Sprintf(" · %d still unresolved", unresolved)
	}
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

// Keep each repair retryable if a file or catalog write fails. A user may
// have moved or changed a copy since the original import.
func (a *App) saveRecoveredJPEG(ctx context.Context, prefix string, item Item) (err error) {
	previous := map[string]time.Time{}
	defer func() {
		if err != nil {
			for path, date := range previous {
				err = errors.Join(err, a.root.Chtimes(path, date, date))
			}
		}
	}()
	for _, path := range item.Paths {
		if !strings.HasPrefix(filepath.ToSlash(path), prefix) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := a.root.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || a.importedJPEGFingerprint(ctx, item.ID, path) == "" {
			if err := ctx.Err(); err != nil {
				return err
			}
			return fmt.Errorf("cannot verify imported JPEG %s", path)
		}
		if err := a.root.Chtimes(path, item.Date, item.Date); err != nil {
			return err
		}
		previous[path] = info.ModTime()
	}
	return a.store.Put(item)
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

const conflictingDate = "Conflicting capture dates for matching copies. Check the date."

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
