package google

import (
	"archive/zip"
	"context"
	"fmt"
	"time"

	"github.com/briandeitte/photo-copy/internal/jpegmeta"
	"github.com/briandeitte/photo-copy/internal/logging"
)

// TakeoutDateSource ranks the evidence for a date, from ZIP time to capture metadata.
type TakeoutDateSource uint8

const (
	// TakeoutZIPDate is the ZIP entry's modification time.
	TakeoutZIPDate TakeoutDateSource = iota + 1
	// TakeoutUploadDate is a possible upload time in the capture field.
	TakeoutUploadDate
	// TakeoutFilenameDate is a camera timestamp in the original filename.
	TakeoutFilenameDate
	// TakeoutEXIFDate is the JPEG's original capture time.
	TakeoutEXIFDate
	// TakeoutSidecarDate is the capture time Google recorded in the sidecar.
	TakeoutSidecarDate
)

// TakeoutDate pairs a recovered timestamp with its source.
type TakeoutDate struct {
	Time   time.Time
	Source TakeoutDateSource
}

// ScanTakeoutDates visits media with a recoverable date from a sidecar, EXIF, or the ZIP header.
// The callback receives the intended extraction path and can read the original bytes.
func ScanTakeoutDates(ctx context.Context, dir string, log *logging.Logger, progress func(int, int), visit func(*zip.File, string, TakeoutDate) error) error {
	paths, err := takeoutZIPs(dir)
	if err != nil {
		return err
	}
	index, err := scanZips(ctx, log, paths)
	if err != nil {
		return err
	}
	batch := log.Batch("[google-takeout] Checking archive dates", len(index.media))
	progress(0, batch.Total)
	for _, group := range groupTakeoutEntries(index.media) {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := scanTakeoutDateGroup(ctx, group, log, visit, batch, progress)
		if err != nil {
			return fmt.Errorf("checking dates in %s: %w", group.zipPath, err)
		}
	}
	return ctx.Err()
}

func scanTakeoutDateGroup(ctx context.Context, group zipGroup, log *logging.Logger, visit func(*zip.File, string, TakeoutDate) error, batch *logging.Batch, progress func(int, int)) error {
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
		batch.Begin(entry.extractionPath())
		f := files[entry.entryName]
		if f == nil {
			err := fmt.Errorf("entry %q has disappeared from the ZIP", entry.entryName)
			batch.End(err)
			return err
		}
		date, err := reimportDate(f, entry, sidecars)
		// Year-folder copies skipped during extraction can still have capture
		// metadata, but their ZIP modification time is not evidence of capture.
		if err == nil && !date.Time.IsZero() {
			err = visit(f, entry.extractionPath(), date)
		}
		batch.End(err)
		if err != nil {
			return err
		}
		progress(batch.Done(), batch.Total)
	}
	return nil
}

func reimportDate(f *zip.File, entry *mediaEntry, sidecars map[zipEntry][]byte) (TakeoutDate, error) {
	var meta takeoutMeta
	missingSidecar := false
	if entry.jsonEntry != nil {
		data := sidecars[*entry.jsonEntry]
		missingSidecar = data == nil
		if parsed, err := parseTakeoutJSON(data); err == nil {
			meta = *parsed
		}
	}
	candidate := photoOrFilenameDate(entry.basename, meta)
	if candidate.Source == TakeoutSidecarDate {
		return candidate, nil
	}
	if isTakeoutJPEG(f.Name) {
		reader, err := f.Open()
		if err != nil {
			return TakeoutDate{}, err
		}
		date := jpegmeta.ReadOriginalDate(reader)
		if err := reader.Close(); err != nil {
			return TakeoutDate{}, err
		}
		if !date.IsZero() {
			return TakeoutDate{Time: date, Source: TakeoutEXIFDate}, nil
		}
	}
	if !candidate.Time.IsZero() {
		return candidate, nil
	}
	if missingSidecar {
		return TakeoutDate{}, nil
	}
	if !entry.skip && f.ModifiedDate != 0 {
		return TakeoutDate{Time: f.Modified, Source: TakeoutZIPDate}, nil
	}
	return TakeoutDate{}, nil
}
