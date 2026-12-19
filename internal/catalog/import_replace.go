package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/briandeitte/photo-copy/internal/google"
	"github.com/briandeitte/photo-copy/internal/media"
	"github.com/briandeitte/photo-copy/internal/transfer"
	bolt "go.etcd.io/bbolt"
)

type importPlan struct {
	SourceID   string `json:"sourceId"`
	SourceName string `json:"sourceName"`
	Replace    bool   `json:"replace"`
}

func (a *App) planImport(source TakeoutSource) (importPlan, error) {
	plan := importPlan{SourceID: source.ID, SourceName: source.Name}
	entries, err := fs.ReadDir(a.root.FS(), ".")
	if err != nil {
		return plan, err
	}
	plan.Replace = len(entries) > 0
	if !plan.Replace {
		err = a.store.db.View(func(tx *bolt.Tx) error {
			for _, name := range []string{"items", "pending-warnings", "vocabulary"} {
				if k, _ := tx.Bucket([]byte(name)).Cursor().First(); k != nil {
					plan.Replace = true
					break
				}
			}
			return nil
		})
	}
	return plan, err
}

func (a *App) importSelected(sourceID, mode string) error {
	return a.startCatalogJob("Import Takeout", func(ctx context.Context) error {
		source, err := a.selectedSource()
		if err != nil {
			return err
		}
		if sourceID != source.ID {
			return fmt.Errorf("the selected source changed; review the import again")
		}
		plan, err := a.planImport(source)
		if err != nil {
			return err
		}
		if plan.Replace && mode == "" {
			return fmt.Errorf("confirm how to handle existing workspace media before importing")
		}
		switch mode {
		case "", "clean", "combine", "replace":
		default:
			return fmt.Errorf("unknown import mode")
		}
		return a.replaceImport(ctx, source, mode)
	})
}

func (a *App) replaceImport(ctx context.Context, source TakeoutSource, mode string) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(err, a.store.flushPayloads())
		}
	}()
	stage := ".takeout-" + revision()
	if err := a.root.Mkdir(stage, 0700); err != nil {
		return err
	}
	discard := true
	defer func() {
		if discard {
			a.setPhase("Cleaning up temporary import files")
			if err := a.root.RemoveAll(stage); err != nil {
				a.activityLogger().Error("[catalog] Could not remove temporary import: %v", err)
			}
		}
	}()
	relative := filepath.Join("sources", source.ID)
	preview := &importPreview{stage: stage, clean: mode == "clean", items: make(map[string]*Item)}
	a.previewMu.Lock()
	a.importing = preview
	a.previewMu.Unlock()
	defer func() {
		a.previewMu.Lock()
		a.importing = nil
		a.previewMu.Unlock()
	}()
	// Reuse the extraction hashes during the sorted walk, which picks the
	// canonical title and attaches warnings across duplicate paths.
	extracted := make(map[string]*Item)
	index := google.WithExtractedFile(func(root *os.Root, path string) error {
		item, err := a.catalogFile(ctx, root, path)
		if err != nil {
			return err
		}
		path = filepath.ToSlash(path)
		extracted[path] = &item
		item.Title = filepath.ToSlash(filepath.Join(filepath.Dir(path), item.Name))
		item.Paths = []string{filepath.ToSlash(filepath.Join(relative, path))}
		a.previewMu.Lock()
		preview.items[item.ID] = &item
		a.previewMu.Unlock()
		return nil
	})
	fresh := filepath.Join(stage, relative)

	log := a.activityLogger()
	log.Info("[catalog] Preparing import of %s", source.Name)
	collisions := map[string]string{}
	record := google.WithCollisionReport(func(actual, requested string) {
		collisions[filepath.ToSlash(filepath.Join(relative, actual))] = filepath.ToSlash(filepath.Join(relative, requested))
	})
	result, err := google.ImportTakeout(ctx, source.Path, filepath.Join(a.root.Name(), fresh), log, false, google.WithExtractionPhase(), google.WithImportProgress(a.progress), google.WithDateWarnings(), record, index)
	if err != nil {
		return err
	}
	if result.Failed > 0 || result.Succeeded == 0 {
		return fmt.Errorf("replacement import did not finish with usable media; the previous import was kept")
	}
	a.setPhase("Indexing media")
	a.jobMu.Lock()
	a.job.Detail = fmt.Sprintf("%d extracted", result.Succeeded)
	a.jobMu.Unlock()
	staged, err := a.root.OpenRoot(fresh)
	if err != nil {
		return err
	}
	items, readErr := a.stageSourceItems(ctx, staged, source, result.Warnings, extracted)
	if err := errors.Join(readErr, staged.Close()); err != nil {
		return err
	}
	// This count describes the incoming export before Combine resolves
	// conflicts with copies already in the workspace.
	summary := fmt.Sprintf("%d extracted · %d unique in export · %d extra copies", result.Succeeded, len(preview.items), len(extracted)-len(preview.items))
	a.jobMu.Lock()
	a.job.Detail = summary
	a.jobMu.Unlock()
	log.Info("[catalog] %s", summary)
	usable := false
	for _, item := range items {
		if item.Size > 0 {
			usable = true
			break
		}
	}
	if !usable {
		return fmt.Errorf("no usable media extracted; the previous library was kept")
	}
	if err := a.recoverDates(ctx, source, stage, items, importRecovery); err != nil {
		return err
	}
	a.setPhase("Updating workspace")
	if mode == "combine" {
		if err := a.keepKnownDates(ctx, stage, items); err != nil {
			return err
		}
	}
	moves, removed, err := a.importMoves(ctx, mode, stage, relative, items, collisions)
	if err != nil {
		return err
	}
	if err := a.store.flushPayloads(); err != nil {
		return err
	}
	warnings, unresolved := 0, 0
	for _, item := range items {
		if slices.ContainsFunc(item.Warnings, unverifiedDate) || slices.Contains(item.Warnings, conflictingDate) {
			unresolved++
		}
		warnings += len(item.Warnings)
	}
	a.jobMu.Lock()
	a.job.Warnings = warnings
	a.job.Detail += fmt.Sprintf(" · Unverified dates: %d", unresolved)
	a.jobMu.Unlock()
	applied := 0
	moving := log.Batch("[catalog] Moving workspace entries", len(moves))
	for _, move := range moves {
		if err = ctx.Err(); err != nil {
			break
		}
		moving.Begin(filepath.Base(move.to))
		if err = a.root.MkdirAll(filepath.Dir(move.to), 0700); err != nil {
			break
		}
		if _, e := a.root.Lstat(move.to); !errors.Is(e, os.ErrNotExist) {
			err = fmt.Errorf("destination unavailable: %s", move.to)
			break
		}
		if err = a.root.Rename(move.from, move.to); err != nil {
			break
		}
		moving.End(nil)
		applied++
	}
	if err == nil {
		a.setPhase("Saving workspace catalog")
		err = a.store.replaceSourceItems(ctx, source.ID, items, mode, removed)
	} else if ctx.Err() == nil {
		moving.End(err)
	}
	if err != nil {
		rollback := log.Batch("[catalog] Restoring workspace entries", applied)
		for i := applied - 1; i >= 0; i-- {
			move := moves[i]
			if e := rollback.Run(filepath.Base(move.from), func() error { return a.root.Rename(move.to, move.from) }); e != nil {
				discard = false
				err = errors.Join(err, fmt.Errorf("restore failed; backup retained in %s: %w", stage, e))
			}
		}
	}
	if err == nil {
		log.Info("[catalog] Workspace updated. Unverified dates: %d. Total warnings: %d", unresolved, warnings)
	}
	return err
}

func (a *App) stageSourceItems(ctx context.Context, root *os.Root, source TakeoutSource, warnings []transfer.ValidationWarning, extracted map[string]*Item) (map[string]Item, error) {
	if a.onIndex != nil {
		a.onIndex()
	}
	byPath := make(map[string][]string)
	for _, warning := range warnings {
		key := filepath.ToSlash(warning.File)
		byPath[key] = append(byPath[key], source.Name+" / "+key+" — "+warning.Message)
	}
	items := make(map[string]Item)
	batch := a.activityLogger().Batch("[catalog] Indexing", len(extracted))
	err := fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) (fileErr error) {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.Type().IsRegular() || !media.IsSupportedFile(path) {
			return nil
		}
		batch.Begin(path)
		defer func() { batch.End(fileErr) }()
		fresh, ok := extracted[path]
		if !ok {
			return fmt.Errorf("missing extraction hash for %q", path)
		}
		item, exists := items[fresh.ID]
		if !exists {
			item = *fresh
			item.Paths = nil
		}
		item.Paths = append(item.Paths, filepath.ToSlash(filepath.Join("sources", source.ID, path)))
		batch.Warnings += len(byPath[path])
		item.Warnings = append(item.Warnings, byPath[path]...)
		items[fresh.ID] = item
		return nil
	})
	return items, err
}

func (s *Store) replaceSourceItems(ctx context.Context, sourceID string, fresh map[string]Item, mode string, removed map[string]bool) error {
	prefix := "sources/" + sourceID + "/"
	return s.db.Update(func(tx *bolt.Tx) error {
		if mode == "clean" {
			for _, name := range []string{"items", "pending-warnings", "vocabulary", migrationBucket} {
				if err := tx.DeleteBucket([]byte(name)); err != nil {
					return err
				}
				if _, err := tx.CreateBucket([]byte(name)); err != nil {
					return err
				}
			}
		}
		items := tx.Bucket([]byte("items"))
		var obsolete [][]byte
		var changes []Item
		if err := items.ForEach(func(key, value []byte) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			var item Item
			if err := decodeItem(value, &item); err != nil {
				return err
			}
			oldSource := sourceMatches(item, sourceID)
			replacement, replaced := fresh[item.ID]
			drop := func(path string) bool {
				path = filepath.ToSlash(path)
				if mode == "combine" {
					return removed[path]
				}
				return strings.HasPrefix(path, prefix)
			}
			if !slices.ContainsFunc(item.Paths, drop) && !replaced {
				return nil
			}
			item.Paths = slices.DeleteFunc(item.Paths, drop)
			if replaced {
				item.Paths = append(item.Paths, replacement.Paths...)
				for _, warning := range replacement.Warnings {
					if !slices.Contains(item.Warnings, warning) {
						item.Warnings = append(item.Warnings, warning)
					}
				}
				trusted := !slices.ContainsFunc(replacement.Warnings, unverifiedDate)
				if trusted {
					item.Warnings = slices.DeleteFunc(item.Warnings, unverifiedDate)
				}
				if trusted && !item.DateEdited && !item.Conflict && replacement.GoogleCorrection != nil {
					item.GoogleCorrection = replacement.GoogleCorrection
				}
				if (trusted || oldSource && mode != "combine") && !item.DateEdited && !item.Conflict && !item.Date.Equal(replacement.Date) {
					item.Date = replacement.Date
					item.Dirty = true
					item.Edited = true
					item.Revision = revision()
				}
				delete(fresh, item.ID)
			}
			if len(item.Paths) == 0 && !item.Migrated && item.CloudRevision == "" {
				obsolete = append(obsolete, slices.Clone(key))
			} else {
				changes = append(changes, item)
			}
			return nil
		}); err != nil {
			return err
		}
		for _, key := range obsolete {
			if err := tx.Bucket([]byte(migrationBucket)).Delete(key); err != nil {
				return err
			}
			if err := items.Delete(key); err != nil {
				return err
			}
		}
		for _, item := range fresh {
			changes = append(changes, item)
		}
		for _, item := range changes {
			if err := ctx.Err(); err != nil {
				return err
			}
			data, err := json.Marshal(item)
			if err != nil {
				return err
			}
			if err := checkpointUpload(tx, item, false); err != nil {
				return err
			}
			if err := items.Put([]byte(item.ID), data); err != nil {
				return err
			}
		}
		if mode == "combine" {
			return ctx.Err()
		}
		pending := tx.Bucket([]byte("pending-warnings")).Cursor()
		for key, _ := pending.Seek([]byte(prefix)); key != nil && strings.HasPrefix(string(key), prefix); key, _ = pending.Seek([]byte(prefix)) {
			if err := pending.Delete(); err != nil {
				return err
			}
		}
		return ctx.Err()
	})
}
