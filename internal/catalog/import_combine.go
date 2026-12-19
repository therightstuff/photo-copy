package catalog

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/briandeitte/photo-copy/internal/media"
)

type duplicatePrompt struct {
	ID       string `json:"id"`
	Incoming string `json:"incoming"`
	Existing string `json:"existing"`
	Rename   string `json:"rename"`
}

// Keep the prompt in job status so a browser reload can resume the decision.
func (a *App) askDuplicate(ctx context.Context, incoming, existing, rename string) (string, error) {
	answer := make(chan string, 1)
	a.jobMu.Lock()
	a.choice = answer
	a.job.Duplicate = &duplicatePrompt{revision(), incoming, existing, rename}
	a.jobMu.Unlock()
	defer func() {
		a.jobMu.Lock()
		a.choice = nil
		a.job.Duplicate = nil
		a.jobMu.Unlock()
	}()
	if a.onDuplicate != nil {
		a.onDuplicate()
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case choice := <-answer:
		if choice == "cancel" {
			return "", context.Canceled
		}
		return choice, nil
	}
}

func (a *App) resolveDuplicate(id, choice string) error {
	a.jobMu.Lock()
	defer a.jobMu.Unlock()
	if a.job.Duplicate == nil || a.job.Duplicate.ID != id {
		return fmt.Errorf("duplicate already handled")
	}
	if choice != "replace" && choice != "rename" && choice != "cancel" {
		return fmt.Errorf("unknown duplicate choice")
	}
	a.choice <- choice
	a.job.Duplicate = nil
	return nil
}

type importMove struct{ from, to string }

func (a *App) importMoves(ctx context.Context, mode, stage, relative string, items map[string]Item, collisions map[string]string) ([]importMove, map[string]bool, error) {
	if mode == "combine" {
		return a.combineMoves(ctx, stage, items, collisions)
	}
	var moves []importMove
	target := relative
	if mode == "clean" {
		entries, err := fs.ReadDir(a.root.FS(), ".")
		if err != nil {
			return nil, nil, err
		}
		for _, e := range entries {
			if e.Name() != stage {
				moves = append(moves, importMove{e.Name(), filepath.Join(stage, "previous", e.Name())})
			}
		}
		target = "sources"
	} else if _, err := a.root.Lstat(relative); err == nil {
		moves = append(moves, importMove{relative, filepath.Join(stage, "previous")})
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	return append(moves, importMove{filepath.Join(stage, target), target}), nil, nil
}

func sourceRelativePath(path string) string {
	parts := strings.SplitN(filepath.ToSlash(path), "/", 3)
	if len(parts) == 3 && parts[0] == "sources" {
		return parts[2]
	}
	return filepath.ToSlash(path)
}

func albumPath(path string) string {
	return strings.ToLower(sourceRelativePath(path))
}

func (a *App) combineMoves(ctx context.Context, stage string, items map[string]Item, collisions map[string]string) ([]importMove, map[string]bool, error) {
	byPath := map[string][]string{}
	byHash := map[string][]string{}
	occupied := map[string]bool{}
	checking := a.activityLogger().Batch("[catalog] Checking existing media", 0)
	err := fs.WalkDir(a.root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() && strings.HasPrefix(path, ".takeout-") {
			return fs.SkipDir
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("cannot combine through a symbolic link: %s", path)
		}
		if !d.Type().IsRegular() || !media.IsSupportedFile(path) {
			return nil
		}
		checking.Begin(filepath.Base(path))
		existing, err := a.catalogFile(ctx, a.root, path)
		checking.End(err)
		if err != nil {
			return err
		}
		byHash[existing.ID] = append(byHash[existing.ID], path)
		key := albumPath(path)
		byPath[key] = append(byPath[key], path)
		occupied[key] = true
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	checking.CompleteStream()
	incoming := map[string]string{}
	var paths []string
	for id, item := range items {
		for _, path := range item.Paths {
			incoming[path] = id
			paths = append(paths, path)
			occupied[albumPath(path)] = true
		}
		item.Paths = nil
		items[id] = item
	}
	// Process the requested path before any numbered copies from the same export.
	slices.SortFunc(paths, func(a, b string) int {
		if (collisions[a] == "") != (collisions[b] == "") {
			if collisions[a] == "" {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	removed := map[string]bool{}
	// The map holds proposed destinations until every decision is final.
	pending := map[string]string{}
	var moves []importMove
	planning := a.activityLogger().Batch("[catalog] Planning combined import", len(paths))
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		planning.Begin(sourceRelativePath(path))
		id := incoming[path]
		dest := path
		if requested := collisions[path]; requested != "" {
			dest = requested
		}
		matches := append(slices.Clone(byPath[albumPath(dest)]), byHash[id]...)
		slices.Sort(matches)
		for _, old := range slices.Compact(matches) {
			if removed[old] && pending[old] == "" {
				continue
			}
			if prior := pending[old]; prior != "" && incoming[prior] != id && albumPath(old) != albumPath(dest) {
				continue
			}
			renamed := path
			if dest == path {
				ext := filepath.Ext(path)
				for n := 1; ; n++ {
					if err := ctx.Err(); err != nil {
						return nil, nil, err
					}
					renamed = fmt.Sprintf("%s_%d%s", strings.TrimSuffix(path, ext), n, ext)
					if !occupied[albumPath(renamed)] {
						break
					}
				}
			}
			choice, err := a.askDuplicate(ctx, path, old, renamed)
			if err != nil {
				planning.End(err)
				return nil, nil, err
			}
			if choice == "rename" {
				dest = renamed
				break
			}
			if pending[old] != "" {
				delete(pending, old)
			} else {
				moves = append(moves, importMove{old, filepath.Join(stage, "previous", old)})
			}
			removed[old] = true
		}
		occupied[albumPath(dest)] = true
		pending[dest] = path
		byPath[albumPath(dest)] = append(byPath[albumPath(dest)], dest)
		byHash[id] = append(byHash[id], dest)
		planning.End(nil)
	}
	var destinations []string
	for dest := range pending {
		destinations = append(destinations, dest)
	}
	slices.Sort(destinations)
	for _, dest := range destinations {
		path := pending[dest]
		id := incoming[path]
		item := items[id]
		moves = append(moves, importMove{filepath.Join(stage, path), dest})
		if len(item.Paths) == 0 {
			item.Name = filepath.Base(dest)
			item.Title = sourceRelativePath(dest)
		}
		item.Paths = append(item.Paths, dest)
		items[id] = item
	}
	for id, item := range items {
		if len(item.Paths) == 0 {
			delete(items, id)
		}
	}
	return moves, removed, nil
}

// Matching bytes can have a better date in a previous export. Apply that
// evidence only to the staged copy so cancelling leaves the library intact.
func (a *App) keepKnownDates(ctx context.Context, stage string, items map[string]Item) error {
	return a.store.Each(func(existing Item) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		item, ok := items[existing.ID]
		if !ok || existing.Date.IsZero() || existing.Conflict {
			return nil
		}
		if !existing.DateEdited && (!slices.ContainsFunc(item.Warnings, unverifiedDate) || slices.ContainsFunc(existing.Warnings, unverifiedDate)) {
			return nil
		}
		for _, path := range item.Paths {
			if err := a.root.Chtimes(filepath.Join(stage, path), existing.Date, existing.Date); err != nil {
				return err
			}
		}
		item.Date = existing.Date
		if existing.DateEdited {
			item.Warnings = slices.DeleteFunc(item.Warnings, unverifiedDate)
		}
		items[item.ID] = item
		return nil
	})
}
