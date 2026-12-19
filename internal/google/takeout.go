package google

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/briandeitte/photo-copy/internal/jpegmeta"
	"github.com/briandeitte/photo-copy/internal/logging"
	"github.com/briandeitte/photo-copy/internal/media"
	"github.com/briandeitte/photo-copy/internal/mp4meta"
	"github.com/briandeitte/photo-copy/internal/transfer"
	"github.com/briandeitte/photo-copy/internal/xmp"
)

const importLogFile = ".photo-copy-import.log"

// importOption configures optional ImportTakeout behavior.
type importOption func(*importConfig)

// WithImportProgress reports processed entries (including skips and failures)
// against the scan total. The callback runs on the importing goroutine.
func WithImportProgress(fn func(done, total int)) importOption {
	return func(cfg *importConfig) { cfg.progress = fn }
}

// WithDateWarnings flags files without capture evidence for catalog review.
func WithDateWarnings() importOption { return func(cfg *importConfig) { cfg.dateWarnings = true } }

// UnverifiedDate marks a fallback that a stronger duplicate may later resolve.
const UnverifiedDate = "Capture date unavailable. Check the upload or archive date."

// WithCollisionReport records requested paths for automatically numbered copies.
func WithCollisionReport(fn func(actual, requested string)) importOption {
	return func(cfg *importConfig) { cfg.collision = fn }
}

// WithExtractionPhase labels this operation as one step of a larger import.
func WithExtractionPhase() importOption {
	return func(cfg *importConfig) { cfg.extractionPhase = true }
}

// WithExtractedFile visits each completed file after metadata has been applied.
// The root is valid only during the callback. An error stops extraction.
func WithExtractedFile(fn func(*os.Root, string) error) importOption {
	return func(cfg *importConfig) { cfg.extractedFile = fn }
}

type importConfig struct {
	extractedFile   func(*os.Root, string) error
	extractionPhase bool
	collision       func(string, string)
	dateWarnings    bool
	progress        func(int, int)
	afterExtract    func() // called after each successful file extraction; nil in production
	beforeExtract   func() // called before each extractFile call; nil in production
}

// withAfterExtract returns an option that calls fn after each successful extraction.
// Used by tests for deterministic cancellation.
func withAfterExtract(fn func()) importOption {
	return func(cfg *importConfig) { cfg.afterExtract = fn }
}

// withBeforeExtract returns an option that calls fn before each extractFile call,
// after the top-of-loop context check. Used by tests to cancel mid-extraction.
func withBeforeExtract(fn func()) importOption {
	return func(cfg *importConfig) { cfg.beforeExtract = fn }
}

// ImportTakeout extracts media files from Google Takeout zip archives in takeoutDir
// into outputDir. Album folders are preserved as subdirectories, year folders are
// flattened, and duplicate year-folder entries are skipped. If noMetadata is false,
// JSON sidecar metadata is embedded into extracted files.
func ImportTakeout(ctx context.Context, takeoutDir, outputDir string, log *logging.Logger, noMetadata bool, opts ...importOption) (result *transfer.Result, importErr error) {
	var cfg importConfig
	for _, o := range opts {
		o(&cfg)
	}
	if log == nil {
		log = logging.New(false, nil)
	}

	result = transfer.NewResult("google-takeout", "import", outputDir)
	operation := "Import"
	if cfg.extractionPhase {
		operation = "Extraction"
	}
	log.Info("[google-takeout] %s started", operation)
	defer func() {
		result.Finish()
		outcome := "completed successfully"
		switch {
		case errors.Is(importErr, context.Canceled), errors.Is(importErr, context.DeadlineExceeded):
			outcome = "cancelled"
		case importErr != nil:
			outcome = "failed"
		case result.Failed > 0:
			outcome = "completed with errors"
		case len(result.Warnings) > 0:
			outcome = "completed with warnings"
		}
		log.Info("[google-takeout] %s %s: extracted=%d, skipped=%d, failed=%d, expected=%d, warnings=%d", operation, outcome, result.Succeeded, result.Skipped, result.Failed, result.Expected, len(result.Warnings))
	}()

	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return result, fmt.Errorf("creating output dir: %w", err)
	}

	root, err := os.OpenRoot(outputDir)
	if err != nil {
		return result, fmt.Errorf("opening output directory: %w", err)
	}
	defer func() { _ = root.Close() }()

	imported, err := loadImportLog(root)
	if err != nil {
		return result, fmt.Errorf("reading import log: %w", err)
	}

	zipFiles, err := takeoutZIPs(takeoutDir)
	if err != nil {
		return result, err
	}

	log.Debug("found %d zip files", len(zipFiles))

	// Phase 1: scan all zips to build the index.
	index, err := scanZips(ctx, log, zipFiles)
	if err != nil {
		return result, fmt.Errorf("scanning takeout zips: %w", err)
	}

	// Log skipped duplicates and count non-skipped entries.
	var toExtract []*mediaEntry
	for _, me := range index.media {
		if me.skip {
			log.Debug("dedup: skipping year-folder %s/%s (exists in album)", me.folderName, me.basename)
			continue
		}
		toExtract = append(toExtract, me)
	}

	result.Expected = len(toExtract)
	batch := log.Batch("[google-takeout] Extracting media", result.Expected)
	reportProgress := func() {
		batch.Warnings = len(result.Warnings)
		switch {
		case result.Failed > batch.Failed:
			batch.Fail()
		case result.Skipped > batch.Skipped:
			batch.Skip()
		case result.Succeeded > batch.Succeeded:
			batch.End(nil)
		}
		if cfg.progress != nil {
			cfg.progress(result.Succeeded+result.Skipped+result.Failed, result.Expected)
		}
	}
	reportProgress()

	if len(toExtract) == 0 {
		return result, nil
	}

	log.Info("found %d media files in Google Takeout", result.Expected)

	groups := groupTakeoutEntries(toExtract)

	estimator := transfer.NewEstimator()

	// Phase 2: extract entries, one zip at a time.
	for _, g := range groups {
		if err := ctx.Err(); err != nil {
			return result, err
		}

		r, err := zip.OpenReader(g.zipPath)
		if err != nil {
			log.Error("opening zip %s: %v", g.zipPath, err)
			for _, entry := range g.entries {
				if err := ctx.Err(); err != nil {
					return result, err
				}
				batch.Begin(entry.extractionPath())
				result.RecordError(entry.basename, "opening zip: "+err.Error())
				reportProgress()
			}
			continue
		}

		// Build lookup from entry name to *zip.File.
		zipLookup := make(map[string]*zip.File, len(r.File))
		for _, f := range r.File {
			zipLookup[f.Name] = f
		}

		// Read JSON sidecars needed by this group's entries. Sidecars may be
		// in the current zip or in a different zip part. We only load what's
		// needed for this group, so memory usage stays proportional to one
		// zip's worth of entries rather than the entire export.
		var jsonData map[zipEntry][]byte
		if !noMetadata {
			jsonData = readGroupSidecars(ctx, log, g.entries, g.zipPath, zipLookup)
		}

		zipSkipped := 0
		for _, me := range g.entries {
			if err := ctx.Err(); err != nil {
				_ = r.Close()
				return result, err
			}

			batch.Begin(me.extractionPath())
			f, ok := zipLookup[me.entryName]
			if !ok {
				result.RecordError(me.basename, "entry not found in zip")
				reportProgress()
				estimator.Tick()
				processed := result.Succeeded + result.Skipped + result.Failed
				log.Error("[%d/%d] %sentry %s not found in zip %s", processed, result.Expected, estimator.Estimate(result.Expected-processed), me.entryName, g.zipPath)
				continue
			}

			// Determine destination path: album -> subdirectory, year -> flat.
			// relPath is the source-key form used for the import log so that
			// collision-renamed files still skip on rerun. displayPath reflects
			// the actual on-disk name and is used for user-facing logs.
			relPath := me.extractionPath()

			// Skip files already recorded in the import log.
			if imported[relPath] {
				log.Debug("skipping %s (already imported)", relPath)
				result.RecordSkip(1)
				reportProgress()
				zipSkipped++
				continue
			}

			// Keep the original resume key, but resolve collisions using the real format.
			requested := relPath
			if isTakeoutJPEG(relPath) {
				// Extraction below reopens and validates the complete entry, including CRC.
				if header, err := f.Open(); err == nil {
					requested = media.ImageName(relPath, header)
					_ = header.Close()
				}
			}
			destPath, displayPath := requested, requested
			if destDir := filepath.Dir(destPath); destDir != "." {
				if err := root.MkdirAll(me.folderName, 0755); err != nil {
					result.RecordError(me.basename, err.Error())
					reportProgress()
					estimator.Tick()
					processed := result.Succeeded + result.Skipped + result.Failed
					log.Error("[%d/%d] %screating album dir %s: %v", processed, result.Expected, estimator.Estimate(result.Expected-processed), destDir, err)
					continue
				}
			}

			// Handle filename collisions.
			if _, err := root.Stat(destPath); err == nil {
				ext := filepath.Ext(requested)
				base := strings.TrimSuffix(filepath.Base(requested), ext)
				dir := filepath.Dir(destPath)
				collisionErr := false
				for i := 1; ; i++ {
					destPath = filepath.Join(dir, fmt.Sprintf("%s_%d%s", base, i, ext))
					if _, serr := root.Stat(destPath); errors.Is(serr, os.ErrNotExist) {
						break
					} else if serr != nil {
						result.RecordError(me.basename, fmt.Sprintf("checking destination: %v", serr))
						reportProgress()
						estimator.Tick()
						processed := result.Succeeded + result.Skipped + result.Failed
						log.Error("[%d/%d] %schecking destination %s: %v", processed, result.Expected, estimator.Estimate(result.Expected-processed), destPath, serr)
						collisionErr = true
						break
					}
				}
				if collisionErr {
					continue
				}
				// Update displayPath (but not relPath) to reflect the
				// collision-renamed filename. relPath stays on the source
				// basename so reruns can skip via the import log.
				if me.isYearFolder || me.folderName == "" {
					displayPath = filepath.Base(destPath)
				} else {
					displayPath = filepath.Join(me.folderName, filepath.Base(destPath))
				}
				if cfg.collision != nil {
					cfg.collision(destPath, requested)
				}
				log.Debug("duplicate filename %s, saving as %s", me.basename, filepath.Base(destPath))
			} else if !errors.Is(err, os.ErrNotExist) {
				result.RecordError(me.basename, err.Error())
				reportProgress()
				estimator.Tick()
				processed := result.Succeeded + result.Skipped + result.Failed
				log.Error("[%d/%d] %schecking destination %s: %v", processed, result.Expected, estimator.Estimate(result.Expected-processed), destPath, err)
				continue
			}

			log.Debug("extracting %s -> %s", me.entryName, destPath)

			if cfg.beforeExtract != nil {
				cfg.beforeExtract()
			}
			if err := extractFile(ctx, f, root, destPath); err != nil {
				if ctx.Err() != nil {
					_ = r.Close()
					return result, ctx.Err()
				}
				result.RecordError(me.basename, err.Error())
				reportProgress()
				estimator.Tick()
				processed := result.Succeeded + result.Skipped + result.Failed
				log.Error("[%d/%d] %sextracting %s: %v", processed, result.Expected, estimator.Estimate(result.Expected-processed), me.entryName, err)
				continue
			}

			info, statErr := root.Stat(destPath)
			if statErr == nil {
				result.RecordSuccess(info.Size())
			} else {
				result.RecordSuccess(0)
			}

			var photoDate time.Time
			if !noMetadata {
				var jd []byte
				if me.jsonEntry != nil {
					jd = jsonData[*me.jsonEntry]
				}
				if me.jsonEntry != nil && jd == nil {
					result.Warnings = append(result.Warnings, transfer.ValidationWarning{File: displayPath, Message: "Metadata sidecar unavailable"})
				}
				photoDate = applyTakeoutMetadata(log, me, root, destPath, jd, result, cfg.dateWarnings)
				if photoDate.IsZero() {
					photoDate = takeoutFileDate(root, destPath, me.basename, takeoutMeta{}, me.zipModTime, result, cfg.dateWarnings)
					if !photoDate.IsZero() {
						setTakeoutFileTime(log, root, destPath, photoDate, result)
					}
				}
			}

			if err := appendImportLog(root, relPath); err != nil {
				log.Warn("writing import log for %s: %v", relPath, err)
				result.Warnings = append(result.Warnings, transfer.ValidationWarning{File: displayPath, Message: "Import checkpoint could not be saved"})
			}

			estimator.Tick()
			processed := result.Succeeded + result.Skipped + result.Failed
			detail := ""
			if !photoDate.IsZero() {
				detail = fmt.Sprintf(" (%s)", photoDate.Format("2006-01-02"))
			}
			log.Info("[%d/%d] %sextracted %s%s", processed, result.Expected, estimator.Estimate(result.Expected-processed), displayPath, detail)

			if cfg.extractedFile != nil {
				if err := cfg.extractedFile(root, destPath); err != nil {
					batch.End(err)
					return result, errors.Join(err, r.Close())
				}
			}
			reportProgress()
			if cfg.afterExtract != nil {
				cfg.afterExtract()
			}
		}

		if zipSkipped > 0 {
			processed := result.Succeeded + result.Skipped + result.Failed
			log.Info("[%d/%d] skipped %d already-imported files in %s", processed, result.Expected, zipSkipped, filepath.Base(g.zipPath))
		}

		_ = r.Close()
	}

	return result, nil
}

// applyTakeoutMetadata embeds metadata (title, description, creation date) into
// the extracted file using the pre-read JSON sidecar data. If jsonData is nil,
// the file has no matched sidecar and metadata is skipped. Returns the photo
// date used (or zero time if none was resolved) so callers can reuse it for
// logging.
func applyTakeoutMetadata(log *logging.Logger, entry *mediaEntry, root *os.Root, destPath string, jsonData []byte, result *transfer.Result, warn bool) time.Time {
	if jsonData == nil {
		log.Debug("no JSON sidecar for %s, skipping metadata", entry.basename)
		return time.Time{}
	}

	meta, err := parseTakeoutJSON(jsonData)
	if err != nil {
		log.Warn("parsing JSON sidecar for %s: %v", entry.basename, err)
		result.Warnings = append(result.Warnings, transfer.ValidationWarning{File: destPath, Message: "Could not read the metadata JSON. Check the date and description."})
		return time.Time{}
	}

	photoDate := takeoutFileDate(root, destPath, entry.basename, *meta, entry.zipModTime, result, warn)

	// A sibling's sidecar supplies the capture date but may describe other edits.
	if entry.sharedSidecar {
		if !photoDate.IsZero() {
			setTakeoutFileTime(log, root, destPath, photoDate, result)
		}
		return photoDate
	}

	ext := strings.ToLower(filepath.Ext(destPath))

	// Set MP4 container creation time before XMP (gomp4 can't parse UUID boxes).
	if !photoDate.IsZero() && (ext == ".mp4" || ext == ".mov") {
		if err := mp4meta.SetCreationTimeInRoot(root, destPath, photoDate); err != nil {
			log.Warn("setting MP4 metadata for %s: %v", entry.basename, err)
			result.Warnings = append(result.Warnings, transfer.ValidationWarning{File: destPath, Message: "Could not set the video creation date."})
		}
	}

	xmpMeta := xmp.Metadata{
		Title:       meta.Title,
		Description: meta.Description,
		CreateDate:  photoDate,
	}
	if !xmpMeta.IsEmpty() {
		switch ext {
		case ".jpg", ".jpeg":
			if err := jpegmeta.SetMetadataInRoot(root, destPath, xmpMeta); err != nil {
				log.Warn("setting JPEG XMP metadata for %s: %v", entry.basename, err)
				result.Warnings = append(result.Warnings, transfer.ValidationWarning{File: destPath, Message: "Could not embed JPEG title and description."})
			}
		case ".mp4", ".mov":
			if err := mp4meta.SetXMPMetadataInRoot(root, destPath, xmpMeta); err != nil {
				log.Warn("setting MP4 XMP metadata for %s: %v", entry.basename, err)
				result.Warnings = append(result.Warnings, transfer.ValidationWarning{File: destPath, Message: "Could not embed video title and description."})
			}
		}
	}

	if !photoDate.IsZero() {
		if err := root.Chtimes(destPath, photoDate, photoDate); err != nil {
			log.Warn("setting file time for %s: %v", entry.basename, err)
			result.Warnings = append(result.Warnings, transfer.ValidationWarning{File: destPath, Message: "Could not set the file modification date."})
		}
	}

	return photoDate
}

// Camera filenames carry local wall time. Use UTC when no offset is available.
var cameraStamp = regexp.MustCompile(`(?i)^(?:(?:IMG|VID|PXL|MVIMG|Screenshot)[_ -])?((?:19|20)[0-9]{6})[_ -]([0-9]{6})(?:[^0-9]|$)`)

func filenameDate(path string) time.Time {
	m := cameraStamp.FindStringSubmatch(filepath.Base(path))
	if m == nil {
		return time.Time{}
	}
	date, err := time.Parse("20060102150405", m[1]+m[2])
	if err != nil {
		return time.Time{}
	}
	return date
}

func takeoutFileDate(root *os.Root, path, originalName string, meta takeoutMeta, zipDate time.Time, result *transfer.Result, warn bool) time.Time {
	candidate := photoOrFilenameDate(originalName, meta)
	if candidate.Source == TakeoutSidecarDate {
		return candidate.Time
	}
	if isTakeoutJPEG(path) || meta.PhotoTakenTime.IsZero() && isMovie(path) {
		file, err := root.Open(path)
		if err == nil {
			defer func() { _ = file.Close() }()
			if isTakeoutJPEG(path) {
				if date := jpegmeta.ReadOriginalDate(file); !date.IsZero() {
					return date
				}
			} else if date, err := mp4meta.ReadCreationTimeFrom(file); err == nil && date.Unix() > 0 && date.Year() <= 9999 {
				return date
			}
		}
	}
	if isMovie(originalName) && meta.PhotoTakenTime.IsZero() {
		if date := filenameDate(originalName); !date.IsZero() {
			return date
		}
	}
	if !candidate.Time.IsZero() {
		return candidate.Time
	}
	if warn {
		result.Warnings = append(result.Warnings, transfer.ValidationWarning{File: path, Message: UnverifiedDate})
	}
	if !meta.CreationTime.IsZero() {
		return meta.CreationTime
	}
	return zipDate
}

func isMovie(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".mov" || ext == ".mp4" || ext == ".m4v"
}

func photoOrFilenameDate(name string, meta takeoutMeta) TakeoutDate {
	// Google Photos date edits live in the sidecar, even when the original
	// camera date is still present. Keep likely batch uploads as fallbacks.
	nearUpload := !meta.CreationTime.IsZero() && meta.CreationTime.Sub(meta.PhotoTakenTime).Abs() <= time.Second
	placeholder := meta.CreationTime.IsZero() && placeholderName.MatchString(filepath.Base(name))
	if !meta.PhotoTakenTime.IsZero() && (isMovie(name) || !nearUpload && !placeholder) {
		return TakeoutDate{Time: meta.PhotoTakenTime, Source: TakeoutSidecarDate}
	}
	if date := filenameDate(name); !date.IsZero() && !isMovie(name) {
		return TakeoutDate{Time: date, Source: TakeoutFilenameDate}
	}
	return TakeoutDate{Time: meta.PhotoTakenTime, Source: TakeoutUploadDate}
}

var placeholderName = regexp.MustCompile(`(?i)^\[UNSET\](?:\(\d+\))?\.jpe?g$`)

func isTakeoutJPEG(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		return true
	default:
		return false
	}
}

func setTakeoutFileTime(log *logging.Logger, root *os.Root, path string, date time.Time, result *transfer.Result) {
	if err := root.Chtimes(path, date, date); err != nil {
		log.Warn("setting file time for %s: %v", path, err)
		result.Warnings = append(result.Warnings, transfer.ValidationWarning{File: path, Message: "Could not set the file modification date."})
	}
}

// readGroupSidecars reads JSON sidecar data needed by a group of media entries.
// Sidecars whose recorded zipPath matches currentZipPath are read directly from
// zipLookup (the already-open zip). Sidecars in other zips are opened on demand.
func readGroupSidecars(ctx context.Context, log *logging.Logger, entries []*mediaEntry, currentZipPath string, zipLookup map[string]*zip.File) map[zipEntry][]byte {
	jsonData := make(map[zipEntry][]byte)

	total := 0
	for _, entry := range entries {
		if entry.jsonEntry != nil {
			total++
		}
	}
	batch := log.Batch("[google-takeout] Reading sidecars for "+strconv.Quote(filepath.Base(currentZipPath)), total)
	read := func(ref zipEntry, file *zip.File) {
		batch.Begin(filepath.Base(ref.entryName))
		if file == nil {
			log.Warn("missing JSON sidecar %q", ref.entryName)
		} else if data := readZipEntry(ctx, log, file, ref.entryName); data != nil {
			jsonData[ref] = data
			batch.End(nil)
			return
		}
		if ctx.Err() != nil {
			batch.End(ctx.Err())
			return
		}
		batch.Warnings++
		batch.Skip()
	}

	// Separate sidecars into local (same zip, already open) and external.
	externalByZip := make(map[string][]zipEntry)

	for _, me := range entries {
		if ctx.Err() != nil {
			return jsonData
		}
		if me.jsonEntry == nil {
			continue
		}
		if me.jsonEntry.zipPath == currentZipPath {
			// Sidecar is in the current zip — read directly from the open reader.
			read(*me.jsonEntry, zipLookup[me.jsonEntry.entryName])
		} else {
			// Sidecar is in a different zip part.
			externalByZip[me.jsonEntry.zipPath] = append(
				externalByZip[me.jsonEntry.zipPath],
				*me.jsonEntry,
			)
		}
	}

	// Open each external zip, read the needed sidecars, then close.
	for zp, refs := range externalByZip {
		if ctx.Err() != nil {
			return jsonData
		}
		r, err := zip.OpenReader(zp)
		if err != nil {
			log.Warn("opening zip for sidecars %q: %v", zp, err)
			batch.Warnings++
			for _, ref := range refs {
				if ctx.Err() != nil {
					return jsonData
				}
				batch.Begin(filepath.Base(ref.entryName))
				batch.Skip()
			}
			continue
		}
		lookup := make(map[string]*zip.File, len(r.File))
		for _, f := range r.File {
			lookup[f.Name] = f
		}
		for _, ref := range refs {
			if ctx.Err() != nil {
				break
			}
			read(ref, lookup[ref.entryName])
		}
		_ = r.Close()
	}

	return jsonData
}

// readZipEntry reads the full contents of a zip file entry.
func readZipEntry(ctx context.Context, log *logging.Logger, f *zip.File, name string) []byte {
	rc, err := f.Open()
	if err != nil {
		log.Warn("opening JSON sidecar %s: %v", name, err)
		return nil
	}
	data := bytes.NewBuffer(make([]byte, 0, 512))
	_, err = copyWithContext(ctx, data, rc)
	_ = rc.Close()
	if err != nil {
		log.Warn("reading JSON sidecar %s: %v", name, err)
		return nil
	}
	return data.Bytes()
}

func extractFile(ctx context.Context, f *zip.File, root *os.Root, destPath string) (err error) {
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("opening zip entry: %w", err)
	}
	defer func() { _ = rc.Close() }()

	out, err := root.OpenFile(destPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return fmt.Errorf("creating %s: %w", destPath, err)
	}
	defer func() {
		if cerr := out.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()

	const maxFileSize = 10 << 30 // 10 GB
	reader := io.LimitReader(rc, maxFileSize+1)
	written, err := copyWithContext(ctx, out, reader)
	if err != nil {
		_ = out.Close()
		_ = root.Remove(destPath)
		return err
	}
	if written > maxFileSize {
		_ = out.Close()
		_ = root.Remove(destPath)
		return fmt.Errorf("zip entry exceeds %d byte limit: %s", maxFileSize, f.Name)
	}
	return nil
}

// loadImportLog reads the import log and returns a set of relative paths
// that have already been imported.
func loadImportLog(root *os.Root) (map[string]bool, error) {
	result := make(map[string]bool)

	f, err := root.Open(importLogFile)
	if err != nil {
		if os.IsNotExist(err) {
			return result, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" {
			result[line] = true
		}
	}
	return result, scanner.Err()
}

// appendImportLog appends a relative path to the import log.
func appendImportLog(root *os.Root, relPath string) (err error) {
	f, err := root.OpenFile(importLogFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()

	_, err = fmt.Fprintln(f, relPath)
	return err
}

// copyWithContext copies from src to dst, checking for context cancellation
// between chunks to allow prompt cancellation of large file copies.
func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 32*1024)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		nr, er := src.Read(buf)
		if nr > 0 {
			nw, ew := dst.Write(buf[:nr])
			if nw > 0 {
				written += int64(nw)
			}
			if ew != nil {
				return written, ew
			}
		}
		if er != nil {
			if er == io.EOF {
				return written, nil
			}
			return written, er
		}
	}
}

func takeoutZIPs(takeoutDir string) ([]string, error) {
	entries, err := os.ReadDir(takeoutDir)
	if err != nil {
		return nil, fmt.Errorf("reading takeout dir: %w", err)
	}

	var zipFiles []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".zip") {
			zipFiles = append(zipFiles, filepath.Join(takeoutDir, e.Name()))
		}
	}

	if len(zipFiles) == 0 {
		return nil, fmt.Errorf("no zip files found in %s", takeoutDir)
	}

	return zipFiles, nil
}

type zipGroup struct {
	zipPath string
	entries []*mediaEntry
}

func groupTakeoutEntries(entries []*mediaEntry) []zipGroup {
	groupOrder := make(map[string]int) // zipPath -> index in groups
	var groups []zipGroup
	for _, me := range entries {
		idx, ok := groupOrder[me.zipPath]
		if !ok {
			idx = len(groups)
			groupOrder[me.zipPath] = idx
			groups = append(groups, zipGroup{zipPath: me.zipPath})
		}
		groups[idx].entries = append(groups[idx].entries, me)
	}

	return groups
}
