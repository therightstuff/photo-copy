package google

import (
	"archive/zip"
	"context"
	"fmt"
	"time"

	"github.com/briandeitte/photo-copy/internal/jpegmeta"
	"github.com/briandeitte/photo-copy/internal/logging"
)

// ScanTakeoutDates visits media with a recoverable date from a sidecar, EXIF, or the ZIP header.
// The callback can read the original bytes to identify the item.
func ScanTakeoutDates(ctx context.Context, dir string, log *logging.Logger, progress func(int, int), visit func(*zip.File, time.Time) error) error {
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
			date, err := reimportDate(f, entry, sidecars)
			if err != nil {
				return err
			}
			if !date.IsZero() {
				if err := visit(f, date); err != nil {
					return err
				}
			}
		}
		advance()
	}
	return nil
}

func reimportDate(f *zip.File, entry *mediaEntry, sidecars map[zipEntry][]byte) (time.Time, error) {
	if entry.jsonEntry != nil {
		data := sidecars[*entry.jsonEntry]
		if data == nil {
			// A currently unavailable sidecar may contain a better capture date.
			return time.Time{}, nil
		}
		if meta, err := parseTakeoutJSON(data); err == nil && !meta.PhotoTakenTime.IsZero() {
			return meta.PhotoTakenTime, nil
		}
	}
	if isTakeoutJPEG(f.Name) {
		reader, err := f.Open()
		if err != nil {
			return time.Time{}, err
		}
		date := jpegmeta.ReadOriginalDate(reader)
		if err := reader.Close(); err != nil {
			return time.Time{}, err
		}
		if !date.IsZero() {
			return date, nil
		}
	}
	if f.ModifiedDate != 0 {
		return f.Modified, nil
	}
	return time.Time{}, nil
}
