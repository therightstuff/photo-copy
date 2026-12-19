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
		err := scanTakeoutDateGroup(ctx, group, log, visit, func() {
			done++
			progress(done, len(index.media))
		})
		if err != nil {
			return fmt.Errorf("checking dates in %s: %w", group.zipPath, err)
		}
	}
	return ctx.Err()
}

func scanTakeoutDateGroup(ctx context.Context, group zipGroup, log *logging.Logger, visit func(*zip.File, string, TakeoutDate) error, advance func()) error {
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
		f := files[entry.entryName]
		if f == nil {
			return fmt.Errorf("entry %q has disappeared from the ZIP", entry.entryName)
		}
		date, err := reimportDate(f, entry, sidecars)
		if err != nil {
			return err
		}
		// Year-folder copies skipped during extraction can still have capture
		// metadata, but their ZIP modification time is not evidence of capture.
		if !date.Time.IsZero() {
			if err := visit(f, entry.extractionPath(), date); err != nil {
				return err
			}
		}
		advance()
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
