package catalog

import (
	"context"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/briandeitte/photo-copy/internal/media"
	"github.com/gen2brain/h265/heic"
)

// Older imports keep their paths so resume logs and source references stay valid.
// Only update records whose current local bytes still match the catalog.
func repairImageNames(ctx context.Context, store *Store, root *os.Root) error {
	var updates []Item
	jpegWarning := func(w string) bool { return strings.HasSuffix(w, "Could not embed JPEG title and description.") }
	err := store.Each(func(item Item) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !slices.ContainsFunc(item.Warnings, jpegWarning) {
			return nil
		}
		for _, path := range item.Paths {
			f, err := root.Open(path)
			if err != nil {
				continue
			}
			info, err := f.Stat()
			if err != nil || !info.Mode().IsRegular() || info.Size() != item.Size {
				_ = f.Close()
				continue
			}
			name := media.ImageName(item.Name, io.NewSectionReader(f, 0, 12))
			if name == item.Name {
				_ = f.Close()
				continue
			}
			id, _, err := hashReader(ctx, f)
			_ = f.Close()
			if err != nil || id != item.ID {
				continue
			}
			if item.Title == item.Name {
				item.Title = name
			}
			item.Name = name
			item.Warnings = slices.DeleteFunc(item.Warnings, jpegWarning)
			item.Revision = revision()
			item.Dirty = true
			updates = append(updates, item)
			break
		}
		return ctx.Err()
	})
	if err != nil || len(updates) == 0 {
		return err
	}
	return store.PutMany(updates)
}

// Bound simultaneous full-resolution decodes when a gallery page loads.
var previewSlots = make(chan struct{}, 2)

func previewImage(w http.ResponseWriter, r *http.Request, name string, body io.Reader, size int64) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".webp":
		w.Header().Set("Content-Type", "image/webp")
	case ".png":
		w.Header().Set("Content-Type", "image/png")
	case ".heic":
		select {
		case previewSlots <- struct{}{}:
			defer func() { <-previewSlots }()
		case <-r.Context().Done():
			return true
		}
		const maxBytes = 64 << 20
		if size > maxBytes {
			http.Error(w, "HEIC preview too large", http.StatusRequestEntityTooLarge)
			return true
		}
		img, err := heic.Decode(io.LimitReader(body, maxBytes), heic.Options{AutoRotate: true, FrameSizeLimit: 50_000_000, Threads: 2})
		if err != nil {
			http.Error(w, "Cannot decode HEIC preview", http.StatusUnprocessableEntity)
			return true
		}
		w.Header().Set("Content-Type", "image/jpeg")
		if r.Context().Err() == nil {
			if err := jpeg.Encode(w, img, &jpeg.Options{Quality: 90}); err != nil {
				return true
			}
		}
		return true
	}
	return false
}
