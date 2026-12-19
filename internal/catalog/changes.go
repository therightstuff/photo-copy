package catalog

import (
	"context"
	"fmt"
	"slices"
	"sync"
)

const undoLimit = 2 * maxSelection

type catalogChange struct {
	id, label     string
	before, after []Item
}

// Mutations hold the operation gate. The mutex also allows reads while a job runs.
type changeHistory struct {
	mu      sync.Mutex
	entries []catalogChange
	cursor  int
}

type changeOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

func (h *changeHistory) options() map[string]changeOption {
	h.mu.Lock()
	defer h.mu.Unlock()
	options := make(map[string]changeOption)
	for action, index := range map[string]int{"undo": h.cursor - 1, "redo": h.cursor} {
		if index >= 0 && index < len(h.entries) {
			c := h.entries[index]
			options[action] = changeOption{c.id, c.label}
		}
	}
	return options
}

func (h *changeHistory) clear() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.entries = nil
	h.cursor = 0
}

// Bulk jobs can replace files or publish revisions. Never replay old snapshots across them.
func (a *App) startCatalogJob(kind string, fn func(context.Context) error) error {
	return a.start(kind, func(ctx context.Context) error {
		a.changes.clear()
		return fn(ctx)
	})
}

func (a *App) saveChange(label string, before, after []Item) error {
	if err := a.store.PutMany(after); err != nil {
		return err
	}
	// Large selections omit the before image, including when only some
	// selected items needed a readiness change.
	if len(before) != len(after) || len(after) > undoLimit {
		a.changes.clear()
		return nil
	}
	h := &a.changes
	h.mu.Lock()
	defer h.mu.Unlock()
	h.entries = slices.Delete(h.entries, h.cursor, len(h.entries))
	h.entries = append(h.entries, catalogChange{revision(), label, before, after})
	// Bound both single-item history and large batch snapshots.
	count := 0
	for n := len(h.entries) - 1; n >= 0; n-- {
		count += len(h.entries[n].before)
		if count > undoLimit || len(h.entries)-n > 50 {
			h.entries = slices.Delete(h.entries, 0, n+1)
			break
		}
	}
	h.cursor = len(h.entries)
	return nil
}

func (a *App) replay(action, id string) error {
	if !a.gate.TryLock() {
		return fmt.Errorf("another operation is running")
	}
	defer a.gate.Unlock()
	h := &a.changes
	h.mu.Lock()
	defer h.mu.Unlock()
	index, next := h.cursor, h.cursor+1
	if action == "undo" {
		index, next = h.cursor-1, h.cursor-1
	} else if action != "redo" {
		return fmt.Errorf("unknown history action")
	}
	// A second tab may have edited the workspace since this page was loaded.
	if index < 0 || index >= len(h.entries) || h.entries[index].id != id {
		return fmt.Errorf("change history has changed; reload the catalog")
	}
	change := h.entries[index]
	items := change.after
	if action == "undo" {
		items = change.before
	}
	if err := a.store.PutMany(items); err != nil {
		return err
	}
	h.cursor = next
	return nil
}
