package catalog

import (
	"errors"
	"maps"
	"os"
)

// Only completed files are visible. The durable catalog remains untouched
// until the import commits, so failures revert the gallery automatically.
type importPreview struct {
	stage string
	clean bool
	items map[string]*Item
}

func (a *App) galleryItems(visit func(Item) error) (bool, error) {
	a.previewMu.RLock()
	p := a.importing
	// Snapshot immutable entries before scanning the catalog so a large
	// filtered query cannot stall extraction.
	var pending map[string]*Item
	if p != nil {
		pending = maps.Clone(p.items)
	}
	a.previewMu.RUnlock()
	if p == nil {
		return false, a.store.Each(visit)
	}

	if !p.clean {
		err := a.store.Each(func(item Item) error {
			delete(pending, item.ID)
			return visit(item)
		})
		if err != nil {
			return false, err
		}
	}
	for _, item := range pending {
		if err := visit(*item); err != nil {
			return p.clean, err
		}
	}
	return p.clean, nil
}

func (a *App) galleryItem(id string) (Item, string, error) {
	a.previewMu.RLock()
	defer a.previewMu.RUnlock()
	p := a.importing
	if p == nil || !p.clean {
		item, err := a.store.Get(id)
		if p == nil || !errors.Is(err, os.ErrNotExist) {
			return item, "", err
		}
	}
	item, ok := p.items[id]
	if !ok {
		return Item{}, "", os.ErrNotExist
	}
	return *item, p.stage, nil
}
