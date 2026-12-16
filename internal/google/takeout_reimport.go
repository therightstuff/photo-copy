package google

import (
	"archive/zip"
	"context"
	"fmt"
	"time"

	"github.com/briandeitte/photo-copy/internal/logging"
)

// ScanTakeoutDateFallbacks visits media whose old import could have omitted the
// ZIP date. The callback can read the original bytes to identify the item.
func ScanTakeoutDateFallbacks(ctx context.Context, dir string, log *logging.Logger, progress func(int, int), visit func(*zip.File, time.Time) error) error {
	paths, err := takeoutZIPs(dir)
	if err != nil {
		return err
	}
	index, err := scanZips(ctx, paths)
	if err != nil {
		return err
	}
	done := 0
	progress(done, len(index.media))
	for _, group := range groupTakeoutEntries(index.media) {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := scanDateFallbackGroup(ctx, group, log, visit, func() {
			done++
			progress(done, len(index.media))
		})
		if err != nil {
			return fmt.Errorf("checking dates in %s: %w", group.zipPath, err)
		}
	}
	return ctx.Err()
}

func scanDateFallbackGroup(ctx context.Context, group zipGroup, log *logging.Logger, visit func(*zip.File, time.Time) error, advance func()) error {
	r, err := zip.OpenReader(group.zipPath)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	files := make(map[string]*zip.File, len(r.File))
	for _, f := range r.File {
		files[f.Name] = f
	}
	sidecars := readGroupSidecars(ctx, log, group.entries, group.zipPath, files)
	for _, entry := range group.entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.skip {
			f := files[entry.entryName]
			if f == nil {
				return fmt.Errorf("entry %q has disappeared from the ZIP", entry.entryName)
			}
			if f.ModifiedDate != 0 && !f.Modified.IsZero() && needsZIPDate(entry, sidecars) {
				if err := visit(f, f.Modified); err != nil {
					return err
				}
			}
		}
		advance()
	}
	return nil
}

func needsZIPDate(entry *mediaEntry, sidecars map[zipEntry][]byte) bool {
	if entry.jsonEntry == nil {
		return true
	}
	data := sidecars[*entry.jsonEntry]
	if data == nil {
		// An I/O failure while reading a sidecar is not evidence it was unusable at import time.
		return false
	}
	_, err := parseTakeoutJSON(data)
	return err != nil
}
