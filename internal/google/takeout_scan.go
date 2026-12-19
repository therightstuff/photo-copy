package google

import (
	"archive/zip"
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/briandeitte/photo-copy/internal/logging"
	"github.com/briandeitte/photo-copy/internal/media"
)

// normalizedBasename returns a case-folded NFC-normalized basename for dedup comparisons.
func normalizedBasename(s string) string {
	return norm.NFC.String(strings.ToLower(s))
}

// editedSuffixes are localized suffixes Google appends to edited photos.
// The JSON sidecar matches the original filename without the suffix.
var editedSuffixes = []string{
	"-edited",
	"-bearbeitet", // German
	"-modifié",    // French
	"-edytowane",  // Polish
	"-bewerkt",    // Dutch
	"-modificato", // Italian
	"-ha editado", // Spanish
}

// bracketSwapRe matches Google's bracket-swapped JSON naming:
// image.jpg(11).json comes from image(11).jpg
var bracketSwapRe = regexp.MustCompile(`^(.+)(\.\w+)(\(\d+\))\.json$`)

var numberedSuffix = regexp.MustCompile(`\(\d+\)$`)

// matchJSONToMedia finds the media filename that a JSON sidecar belongs to.
// Returns empty string if no match is found.
// Rules applied in order: direct match, truncated (46-char), bracket swap,
// then edited-suffix variants of each.
//
// Google Takeout uses two sidecar naming formats:
//   - Old: "photo.jpg.json"
//   - New: "photo.jpg.supplemental-metadata.json"
func matchJSONToMedia(jsonName string, mediaNames []string) string {
	if !strings.HasSuffix(strings.ToLower(jsonName), ".json") {
		return ""
	}

	// Normalize supplemental-metadata sidecars to the old ".json" format.
	// Google Takeout uses ".supplemental-metadata.json" but truncates long
	// filenames, producing variants like ".supplemental-metada.json",
	// ".supplemental-met.json", or even ".supplemental-.json". Strip
	// the ".supplemental-*" portion between the media extension and ".json".
	normalizedJSON := jsonName
	base := strings.TrimSuffix(normalizedJSON, ".json")
	if i := strings.LastIndex(base, ".supplemental-"); i >= 0 {
		if suffix := numberedSuffix.FindString(base[i:]); suffix != "" {
			// Takeout can number the sidecar after the metadata suffix, even
			// when it omitted the media extension from the sidecar name.
			return matchSupplemental(base[:i], suffix, mediaNames)
		}
		normalizedJSON = base[:i] + ".json"
	}

	// Try direct match and its edited variants
	directBase := strings.TrimSuffix(normalizedJSON, filepath.Ext(normalizedJSON)) // strips .json
	if m := findMedia(directBase, mediaNames); m != "" {
		return m
	}

	// Google truncates JSON sidecar base names to 46 characters.
	if utf8.RuneCountInString(directBase) == 46 {
		if m := findMediaByPrefix(directBase, mediaNames); m != "" {
			return m
		}
	}

	// Try bracket swap: image.jpg(11).json -> image(11).jpg
	if m := bracketSwapRe.FindStringSubmatch(normalizedJSON); m != nil {
		// m[1]="image", m[2]=".jpg", m[3]="(11)"
		swapped := m[1] + m[3] + m[2] // "image(11).jpg"
		if match := findMedia(swapped, mediaNames); match != "" {
			return match
		}
		// Truncated + bracket-swapped: if the JSON base was 46 runes (truncated),
		// also try prefix matching on the swapped stem (m[1]+m[3]).
		if utf8.RuneCountInString(directBase) == 46 {
			swappedStem := m[1] + m[3]
			if match := findMediaByPrefix(swappedStem, mediaNames); match != "" {
				return match
			}
		}
	}

	// Takeout can omit the extension even on the first, unnumbered copy.
	// Require the complete suffix and a unique stem, never a truncated prefix.
	if strings.HasSuffix(base, ".supplemental-metadata") && !media.IsSupportedFile(directBase) && utf8.RuneCountInString(directBase) < 46 {
		return matchSupplemental(directBase, "", mediaNames)
	}

	return ""
}

func matchSupplemental(base, suffix string, mediaNames []string) string {
	ext := ""
	if media.IsSupportedFile(base) {
		ext = filepath.Ext(base)
		base = strings.TrimSuffix(base, ext)
	}
	wanted := norm.NFC.String(base + suffix + ext)
	matched := ""
	for _, name := range mediaNames {
		candidate := name
		if ext == "" {
			candidate = strings.TrimSuffix(name, filepath.Ext(name))
		}
		if norm.NFC.String(candidate) != wanted {
			continue
		}
		if matched != "" {
			// An omitted extension must still identify a unique file.
			return ""
		}
		matched = name
	}
	return matched
}

// findMedia checks if baseName matches a media file directly, or with an
// edited suffix stripped. baseName should be the full media filename the JSON
// refers to (e.g., "photo.jpg").
func findMedia(baseName string, mediaNames []string) string {
	normalized := norm.NFC.String(baseName)
	for _, m := range mediaNames {
		if norm.NFC.String(m) == normalized {
			return m
		}
	}

	// Try edited suffix: JSON is "photo.jpg.json" -> baseName is "photo.jpg"
	// Media might be "photo-edited.jpg"
	ext := filepath.Ext(baseName)
	stem := strings.TrimSuffix(baseName, ext)
	for _, suffix := range editedSuffixes {
		candidate := stem + suffix + ext
		candidateNorm := norm.NFC.String(candidate)
		for _, m := range mediaNames {
			if norm.NFC.String(m) == candidateNorm {
				return m
			}
		}
	}

	return ""
}

// findMediaByPrefix matches a truncated JSON base (46 chars) as a prefix of media filenames.
func findMediaByPrefix(prefix string, mediaNames []string) string {
	normalizedPrefix := norm.NFC.String(prefix)
	for _, m := range mediaNames {
		if strings.HasPrefix(norm.NFC.String(m), normalizedPrefix) {
			return m
		}
	}

	// Also try with edited suffixes stripped from the media name
	for _, m := range mediaNames {
		ext := filepath.Ext(m)
		stem := strings.TrimSuffix(m, ext)
		for _, suffix := range editedSuffixes {
			stripped := strings.TrimSuffix(stem, suffix) + ext
			if strings.HasPrefix(norm.NFC.String(stripped), normalizedPrefix) {
				return m
			}
		}
	}

	return ""
}

// yearFolderRe matches Google Takeout's date-based folder names like "Photos from 2022".
// Valid years: 1800–1899 (18xx), 1900–1999 (19xx), and 2000–2099 (20xx).
var yearFolderRe = regexp.MustCompile(`^Photos from (18|19|20)\d{2}$`)

// isYearFolder reports whether name is a Google Takeout year folder.
func isYearFolder(name string) bool {
	return yearFolderRe.MatchString(name)
}

// mediaEntry represents a single media file found in a Takeout zip.
type mediaEntry struct {
	zipPath       string
	entryName     string // full path within the zip
	folderName    string // immediate parent folder name
	basename      string
	crc           uint32
	size          uint64 // uncompressed file size
	isYearFolder  bool
	skip          bool      // true if deduped away
	jsonEntry     *zipEntry // matched JSON sidecar, if any
	sharedSidecar bool      // inherited from the unedited copy
	zipModTime    time.Time // modification time from zip entry header
}

func (entry *mediaEntry) extractionPath() string {
	if entry.isYearFolder {
		return entry.basename
	}
	return filepath.Join(entry.folderName, entry.basename)
}

// zipEntry is a lightweight reference to a zip file entry (used for JSON sidecars).
type zipEntry struct {
	zipPath   string
	entryName string
}

// scanIndex holds the results of scanning all Takeout zip files.
type scanIndex struct {
	media []*mediaEntry
}

// folderContents groups media and JSON entries found in a single folder.
// The same folder may span multiple zip parts; jsonEntries stores all
// occurrences so matching can prefer the sidecar from the same zip as
// the media file.
type folderContents struct {
	mediaEntries []*mediaEntry
	jsonEntries  map[string][]*zipEntry // basename -> all zipEntries across zips
}

// scanZips reads directory entries from all provided zip files, classifies them,
// matches JSON sidecars to media, and deduplicates year-folder entries that also
// appear in an album folder (same basename and uncompressed size).
//
// JSON sidecars are matched to media across all zip files, not just within the
// same zip. Google Takeout splits large exports into multiple zip parts, and a
// folder's media and JSON sidecar may end up in different parts.
func scanZips(ctx context.Context, log *logging.Logger, zipPaths []string) (*scanIndex, error) {
	batch := log.Batch("[google-takeout] Scanning archives", len(zipPaths))
	// Collect all entries across all zips, grouped by folder name.
	// The same folder can appear in multiple zip parts.
	allFolders := make(map[string]*folderContents)

	for _, zipPath := range zipPaths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := batch.Run(filepath.Base(zipPath), func() error { return scanOneZip(zipPath, allFolders) }); err != nil {
			return nil, err
		}
	}

	// Match JSON sidecars to media within each folder (across all zips).
	var allMedia []*mediaEntry
	type dedupKey struct {
		basename string
		size     uint64
		crc      uint32
	}
	albumKeys := make(map[dedupKey]bool)

	for _, fc := range allFolders {
		mediaNames := make([]string, len(fc.mediaEntries))
		for i, me := range fc.mediaEntries {
			mediaNames[i] = me.basename
		}

		// Build a map from media basename to all matching media entries
		// (same basename can appear in multiple zips within the same folder).
		mediaByName := make(map[string][]*mediaEntry)
		for _, me := range fc.mediaEntries {
			mediaByName[me.basename] = append(mediaByName[me.basename], me)
		}

		for jsonBase, zes := range fc.jsonEntries {
			matched := matchJSONToMedia(jsonBase, mediaNames)
			if matched == "" {
				continue
			}
			// Assign each media entry its best sidecar: prefer same-zip,
			// fall back to first available cross-zip sidecar.
			for _, me := range mediaByName[matched] {
				var best *zipEntry
				for _, ze := range zes {
					if ze.zipPath == me.zipPath {
						best = ze
						break
					}
					if best == nil {
						best = ze
					}
				}
				// Prefer an explicit filename over a stem-only sidecar regardless of map order.
				stemOnly := strings.TrimSuffix(matched, filepath.Ext(matched)) + ".supplemental-metadata.json"
				if jsonBase != stemOnly || (me.jsonEntry == nil && len(zes) == 1) {
					me.jsonEntry = best
				}
			}
		}

		shareOriginalSidecars(mediaByName)

		for _, me := range fc.mediaEntries {
			allMedia = append(allMedia, me)
			if !me.isYearFolder {
				albumKeys[dedupKey{basename: normalizedBasename(me.basename), size: me.size, crc: me.crc}] = true
			}
		}
	}

	// Mark year-folder entries as skipped when an album entry
	// with the same basename, size and checksum exists.
	for _, me := range allMedia {
		if me.isYearFolder {
			key := dedupKey{basename: normalizedBasename(me.basename), size: me.size, crc: me.crc}
			if albumKeys[key] {
				me.skip = true
			}
		}
	}

	return &scanIndex{media: allMedia}, nil
}

// shareOriginalSidecars covers Takeout's separate edited and unedited copies
// when Google exports one sidecar for both. A sidecar matched to the edited copy
// already takes priority. Repeated filenames cannot establish a unique pair.
func shareOriginalSidecars(mediaByName map[string][]*mediaEntry) {
	for name, entries := range mediaByName {
		if len(entries) != 1 || entries[0].jsonEntry != nil {
			continue
		}
		ext := filepath.Ext(name)
		stem := strings.TrimSuffix(name, ext)
		for _, suffix := range editedSuffixes {
			originalStem, edited := strings.CutSuffix(stem, suffix)
			if !edited {
				continue
			}
			originals := mediaByName[originalStem+ext]
			if len(originals) == 1 && originals[0].jsonEntry != nil && !originals[0].sharedSidecar {
				entries[0].jsonEntry = originals[0].jsonEntry
				entries[0].sharedSidecar = true
			}
			break
		}
	}
}

// scanOneZip scans a single zip file and adds its media and JSON entries to
// allFolders, grouped by folder name. The same folder may span multiple zips.
func scanOneZip(zipPath string, allFolders map[string]*folderContents) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open zip %s: %w", zipPath, err)
	}
	defer func() { _ = r.Close() }()

	for _, f := range r.File {
		name := f.Name
		// Only handle entries under "Google Photos/" with a subfolder.
		// Google Takeout zips may use either "Google Photos/..." or
		// "Takeout/Google Photos/..." as the top-level path.
		var rest string
		switch {
		case strings.HasPrefix(name, "Takeout/Google Photos/"):
			rest = strings.TrimPrefix(name, "Takeout/Google Photos/")
		case strings.HasPrefix(name, "Google Photos/"):
			rest = strings.TrimPrefix(name, "Google Photos/")
		default:
			continue
		}
		// Skip the top-level directory entry itself.
		if rest == "" || strings.HasSuffix(name, "/") {
			continue
		}

		// ZIP names use forward slashes on every platform. Reject ambiguous
		// separators and traversal before translating them to filesystem paths.
		if !fs.ValidPath(rest) || strings.ContainsAny(rest, "\\:") || !f.Mode().IsRegular() {
			return fmt.Errorf("unsafe Takeout archive entry %q", name)
		}

		parts := strings.SplitN(rest, "/", 2)
		if len(parts) != 2 {
			// File directly under "Google Photos/" with no subfolder — treat as album.
			parts = []string{"", rest}
		}
		folder := parts[0]
		base := parts[1]

		if _, ok := allFolders[folder]; !ok {
			allFolders[folder] = &folderContents{
				jsonEntries: make(map[string][]*zipEntry),
			}
		}
		fc := allFolders[folder]

		lowerBase := strings.ToLower(base)
		if strings.HasSuffix(lowerBase, ".json") {
			fc.jsonEntries[base] = append(fc.jsonEntries[base], &zipEntry{zipPath: zipPath, entryName: name})
			continue
		}

		if !media.IsSupportedFile(base) {
			continue
		}

		entry := &mediaEntry{
			zipPath:      zipPath,
			entryName:    name,
			folderName:   folder,
			basename:     base,
			size:         f.UncompressedSize64,
			crc:          f.CRC32,
			isYearFolder: isYearFolder(folder),
			zipModTime:   f.Modified,
		}
		fc.mediaEntries = append(fc.mediaEntries, entry)
	}

	return nil
}
