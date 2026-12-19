package catalog

import (
	"net/http"
	"slices"
	"sync"
)

// Keep the sorted membership immutable. Each tab stores only a token and a
// bitmap of exclusions, so reloading never re-runs a changing filter.
type selectionCache struct {
	mu     sync.Mutex
	recent []filterSelection
}

type filterSelection struct {
	Token     string         `json:"token"`
	Rows      []selectionRow `json:"rows"`
	Trashed   bool           `json:"trashed"`
	UndoLimit int            `json:"undoLimit"`
}

type selectionRow struct {
	ID    string `json:"id"`
	Size  int64  `json:"size"`
	Ready bool   `json:"ready,omitempty"`
}

func (c *selectionCache) capture(items []Item) filterSelection {
	snapshot := filterSelection{Token: revision(), Rows: make([]selectionRow, len(items)), UndoLimit: undoLimit}
	for n, i := range items {
		snapshot.Rows[n] = selectionRow{i.ID, i.Size, i.Ready}
		snapshot.Trashed = i.Trashed
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.recent) == 8 {
		c.recent = slices.Delete(c.recent, 0, 1)
	}
	c.recent = append(c.recent, snapshot)
	return snapshot
}

func (c *selectionCache) lookup(w http.ResponseWriter, token string) (filterSelection, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.recent {
		if s.Token == token {
			return s, true
		}
	}
	http.Error(w, "Selection expired. Select matching items again.", http.StatusConflict)
	return filterSelection{}, false
}

type selectionRef struct {
	Token     string `json:"token"`
	Excluded  []byte `json:"excluded"`
	Confirmed bool   `json:"confirmed"`
}

func (a *App) resolveSelection(w http.ResponseWriter, ids *[]string, ref selectionRef, mutation bool) bool {
	if ref.Token == "" {
		return selection(w, *ids)
	}
	snapshot, ok := a.selections.lookup(w, ref.Token)
	if !ok {
		return false
	}
	if *ids != nil || len(ref.Excluded) != (len(snapshot.Rows)+7)/8 {
		http.Error(w, "Invalid selection", http.StatusBadRequest)
		return false
	}
	for n, row := range snapshot.Rows {
		if ref.Excluded[n/8]&(1<<(n%8)) == 0 {
			*ids = append(*ids, row.ID)
		}
	}
	if len(*ids) == 0 || (mutation && len(*ids) > undoLimit && !ref.Confirmed) {
		http.Error(w, "Select items and confirm changes that cannot be undone", http.StatusBadRequest)
		return false
	}
	return true
}

// Compute shared and mixed labels without transferring all catalog records.
func (a *App) selectionLabels(w http.ResponseWriter, r *http.Request) {
	var ref selectionRef
	var ids []string
	if !decode(w, r, &ref) || !a.resolveSelection(w, &ids, ref, false) {
		return
	}
	counts := map[string]int{}
	var category string
	mixed := false
	for n, id := range ids {
		if r.Context().Err() != nil {
			return
		}
		item, err := a.store.Get(id)
		if err != nil {
			http.Error(w, "Selection changed; select items again", http.StatusConflict)
			return
		}
		if n == 0 {
			category = item.Category
		}
		mixed = mixed || category != item.Category
		for _, tag := range item.Tags {
			counts[tag]++
		}
	}
	writeJSON(w, map[string]any{"category": category, "mixed": mixed, "counts": counts})
}
