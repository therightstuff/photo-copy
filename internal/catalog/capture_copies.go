package catalog

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"regexp"

	"github.com/briandeitte/photo-copy/internal/google"
	"github.com/briandeitte/photo-copy/internal/jpegmeta"
)

var albumSuffix = regexp.MustCompile(`\(\d{1,3}\)$`)

func copyAlbum(path, sourceRoot string) string {
	dir := filepath.Dir(path)
	if dir == sourceRoot {
		return ""
	}
	return albumSuffix.ReplaceAllString(filepath.Base(dir), "")
}

// Check the verified local JPEGs after all archive dates are known. This
// makes the result independent of which ZIP contained the original.
func (a *App) matchUploadCopies(ctx context.Context, sourceRoot string, paths map[string]string, dates map[string]google.TakeoutDate, ambiguous map[string]bool) error {
	pixels := make(jpegmeta.PixelIndex)
	resized := make(jpegmeta.ResizedIndex)
	index := a.activityLogger().Batch("[catalog] Indexing photo copies", len(paths))
	for id, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		index.Begin(filepath.Base(path))
		if dates[id].Source > google.TakeoutUploadDate {
			index.Skip()
			continue
		}
		f, err := a.root.Open(path)
		if err != nil {
			index.End(err)
			return err
		}
		// The archive pass already checked undated copies for exact pixels.
		if dates[id].Source == google.TakeoutUploadDate {
			pixels.Add(ctx, f, id)
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			err = errors.Join(err, f.Close())
			index.End(err)
			return err
		}
		resized.Add(ctx, copyAlbum(path, sourceRoot), id, f)
		if err := f.Close(); err != nil {
			index.End(err)
			return err
		}
		index.End(ctx.Err())
	}
	if len(pixels) == 0 && len(resized) == 0 {
		return ctx.Err()
	}
	// Collect matches separately so inferred dates never become evidence.
	matches := make(map[string]google.TakeoutDate)
	conflicts := make(map[string]bool)
	match := a.activityLogger().Batch("[catalog] Comparing photo copies", len(paths))
	for id, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		match.Begin(filepath.Base(path))
		date := dates[id]
		if date.Source <= google.TakeoutUploadDate || ambiguous[id] {
			match.Skip()
			continue
		}
		f, err := a.root.Open(path)
		if err != nil {
			match.End(err)
			return err
		}
		var ids []string
		if len(pixels) > 0 {
			ids = pixels.Match(ctx, f)
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			err = errors.Join(err, f.Close())
			match.End(err)
			return err
		}
		ids = append(ids, resized.Match(ctx, copyAlbum(path, sourceRoot), f)...)
		if err := f.Close(); err != nil {
			match.End(err)
			return err
		}
		for _, target := range ids {
			recordDate(matches, conflicts, target, date)
		}
		match.End(ctx.Err())
	}
	for id, date := range matches {
		dates[id] = date
		if conflicts[id] {
			ambiguous[id] = true
		} else {
			delete(ambiguous, id)
		}
	}
	return ctx.Err()
}

func recordDate(dates map[string]google.TakeoutDate, ambiguous map[string]bool, id string, date google.TakeoutDate) {
	previous := dates[id]
	if date.Source > previous.Source {
		dates[id] = date
		delete(ambiguous, id)
	} else if date.Source == previous.Source && !previous.Time.Equal(date.Time) {
		ambiguous[id] = true
	}
}
