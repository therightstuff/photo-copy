package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	root, err := a.root.OpenRoot(filepath.Join("sources", source.ID))
	switch {
	case err == nil:
		dir, err := root.Open(".")
		if err != nil {
			_ = root.Close()
			return plan, err
		}
		names, readErr := dir.Readdirnames(1)
		if len(names) > 0 {
			plan.Replace = true
		}
		closeErr := errors.Join(dir.Close(), root.Close())
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return plan, errors.Join(readErr, closeErr)
		}
		if closeErr != nil {
			return plan, closeErr
		}
	case !errors.Is(err, os.ErrNotExist):
		return plan, err
	}
	if plan.Replace {
		return plan, nil
	}
	err = a.store.Each(func(item Item) error {
		plan.Replace = plan.Replace || sourceMatches(item, source.ID)
		return nil
	})
	return plan, err
}

func (a *App) importSelected(sourceID string, replace bool) error {
	return a.start("Import Takeout", func(ctx context.Context) error {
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
		if plan.Replace && !replace {
			return fmt.Errorf("confirm replacing the selected source before importing")
		}
		if !plan.Replace {
			return a.importSource(ctx, source)
		}
		return a.replaceImport(ctx, source)
	})
}

func (a *App) replaceImport(ctx context.Context, source TakeoutSource) error {
	stage := ".takeout-" + revision()
	if err := a.root.Mkdir(stage, 0700); err != nil {
		return err
	}
	discard := true
	defer func() {
		if discard {
			if err := a.root.RemoveAll(stage); err != nil {
				a.activityLogger().Error("[catalog] Could not remove temporary import: %v", err)
			}
		}
	}()
	relative := filepath.Join("sources", source.ID)
	fresh := filepath.Join(stage, "fresh")
	backup := filepath.Join(stage, "previous")
	log := a.activityLogger()
	log.Info("[catalog] Preparing clean import of %s", source.Name)
	result, err := google.ImportTakeout(ctx, source.Path, filepath.Join(a.root.Name(), fresh), log, false, google.WithImportProgress(a.progress))
	if err != nil {
		return err
	}
	if result.Failed > 0 || result.Succeeded == 0 {
		return fmt.Errorf("replacement import did not finish with usable media; the previous import was kept")
	}
	staged, err := a.root.OpenRoot(fresh)
	if err != nil {
		return err
	}
	items, readErr := a.stageSourceItems(ctx, staged, source, result.Warnings)
	if err := errors.Join(readErr, staged.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := a.root.MkdirAll("sources", 0700); err != nil {
		return err
	}
	hadPrevious := true
	if err := a.root.Rename(relative, backup); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		hadPrevious = false
	}
	restore := func(cause error) error {
		if !hadPrevious {
			return cause
		}
		if err := a.root.Rename(backup, relative); err != nil {
			discard = false
			return errors.Join(cause, fmt.Errorf("could not restore the previous import from %s: %w", backup, err))
		}
		return cause
	}
	if err := a.root.Rename(fresh, relative); err != nil {
		return restore(err)
	}
	if err := a.store.replaceSourceItems(ctx, source.ID, items); err != nil {
		if moveErr := a.root.Rename(relative, fresh); moveErr != nil {
			discard = false
			return errors.Join(err, fmt.Errorf("could not move the replacement aside; previous media retained in %s: %w", backup, moveErr))
		}
		return restore(err)
	}
	a.jobMu.Lock()
	a.job.Detail = fmt.Sprintf("%d extracted", result.Succeeded)
	a.job.Warnings = len(result.Warnings)
	a.jobMu.Unlock()
	return a.reimportDates(ctx, source)
}

func (a *App) stageSourceItems(ctx context.Context, root *os.Root, source TakeoutSource, warnings []transfer.ValidationWarning) (map[string]Item, error) {
	byPath := make(map[string][]string)
	for _, warning := range warnings {
		key := filepath.ToSlash(warning.File)
		byPath[key] = append(byPath[key], source.Name+" / "+key+" — "+warning.Message)
	}
	items := make(map[string]Item)
	err := fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.Type().IsRegular() || !media.IsSupportedFile(path) {
			return nil
		}
		fresh, err := a.catalogFile(ctx, root, path)
		if err != nil {
			return err
		}
		item, exists := items[fresh.ID]
		if !exists {
			item = fresh
		}
		item.Paths = append(item.Paths, filepath.ToSlash(filepath.Join("sources", source.ID, path)))
		item.Warnings = append(item.Warnings, byPath[path]...)
		items[fresh.ID] = item
		return nil
	})
	return items, err
}

func (s *Store) replaceSourceItems(ctx context.Context, sourceID string, fresh map[string]Item) error {
	prefix := "sources/" + sourceID + "/"
	return s.db.Update(func(tx *bolt.Tx) error {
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
			if !oldSource && !replaced {
				return nil
			}
			item.Paths = slices.DeleteFunc(item.Paths, func(path string) bool {
				return strings.HasPrefix(filepath.ToSlash(path), prefix)
			})
			if replaced {
				item.Paths = append(item.Paths, replacement.Paths...)
				for _, warning := range replacement.Warnings {
					if !slices.Contains(item.Warnings, warning) {
						item.Warnings = append(item.Warnings, warning)
					}
				}
				if oldSource && !item.DateEdited && !item.Conflict && !item.Date.Equal(replacement.Date) {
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
			if err := items.Put([]byte(item.ID), data); err != nil {
				return err
			}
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
