// Package mp4meta provides utilities for editing MP4/MOV container metadata.
package mp4meta

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	gomp4 "github.com/abema/go-mp4"
	"github.com/briandeitte/photo-copy/internal/rootfile"
	"github.com/briandeitte/photo-copy/internal/xmp"
)

// xmpUUID is the UUID identifying an XMP metadata box in an MP4/MOV container.
var xmpUUID = []byte{0xBE, 0x7A, 0xCF, 0xCB, 0x97, 0xA9, 0x42, 0xE8, 0x9C, 0x71, 0x99, 0x94, 0x91, 0xE3, 0xAF, 0xAC}

// buildUUIDBox builds a UUID box containing the given payload with the XMP UUID.
func buildUUIDBox(payload []byte) []byte {
	size := uint32(8 + 16 + len(payload)) // 4 size + 4 "uuid" + 16 UUID + payload
	box := make([]byte, 0, size)
	box = binary.BigEndian.AppendUint32(box, size)
	box = append(box, 'u', 'u', 'i', 'd')
	box = append(box, xmpUUID...)
	box = append(box, payload...)
	return box
}

// insertOrReplaceUUIDBox walks the top-level MP4 boxes in data, skipping any
// existing XMP UUID box, and appends a new one at the end of the file.
//
// The UUID box is always appended at EOF rather than inserted after moov to
// avoid shifting the mdat box. Inserting between moov and mdat would break
// the absolute byte offsets in stco/co64 sample tables, corrupting playback.
func insertOrReplaceUUIDBox(data []byte, xmpPayload []byte) ([]byte, error) {
	out := make([]byte, 0, len(data)+8+16+len(xmpPayload))
	pos := 0

	for pos+8 <= len(data) {
		boxSize := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		boxType := string(data[pos+4 : pos+8])

		headerSize := 8
		switch boxSize {
		case 0:
			// Extends to EOF.
			boxSize = len(data) - pos
		case 1:
			// 64-bit extended size.
			if pos+16 > len(data) {
				// Malformed: copy remaining and stop.
				out = append(out, data[pos:]...)
				out = append(out, buildUUIDBox(xmpPayload)...)
				return out, nil
			}
			extSize := binary.BigEndian.Uint64(data[pos+8 : pos+16])
			if extSize > uint64(len(data)) {
				// Invalid: copy remaining and stop.
				out = append(out, data[pos:]...)
				out = append(out, buildUUIDBox(xmpPayload)...)
				return out, nil
			}
			boxSize = int(extSize)
			headerSize = 16
		}

		if boxSize < headerSize || pos+boxSize > len(data) {
			// Malformed box: copy remaining and stop.
			out = append(out, data[pos:]...)
			break
		}

		// Skip existing XMP UUID box.
		if boxType == "uuid" && pos+headerSize+16 <= pos+boxSize {
			if string(data[pos+headerSize:pos+headerSize+16]) == string(xmpUUID) {
				pos += boxSize
				continue
			}
		}

		// Copy this box through.
		out = append(out, data[pos:pos+boxSize]...)
		pos += boxSize
	}

	// Always append UUID box at EOF to avoid shifting mdat.
	out = append(out, buildUUIDBox(xmpPayload)...)
	return out, nil
}

// SetXMPMetadata writes XMP metadata into an MP4/MOV file as a UUID box.
// It inserts or replaces any existing XMP UUID box. The original file is only
// replaced on success; permissions are preserved.
func SetXMPMetadata(filePath string, meta xmp.Metadata) error {
	root, err := os.OpenRoot(filepath.Dir(filePath))
	if err != nil {
		return fmt.Errorf("opening media directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	return SetXMPMetadataInRoot(root, filepath.Base(filePath), meta)
}

// SetXMPMetadataInRoot updates metadata without following paths outside root.
func SetXMPMetadataInRoot(root *os.Root, filePath string, meta xmp.Metadata) error {
	info, err := root.Stat(filePath)
	if err != nil {
		return fmt.Errorf("stat %s: %w", filePath, err)
	}
	perm := info.Mode().Perm()

	data, err := root.ReadFile(filePath)
	if err != nil {
		return fmt.Errorf("reading %s: %w", filePath, err)
	}

	if len(data) < 8 {
		return fmt.Errorf("%s is too small to be a valid MP4 file", filePath)
	}

	// Basic validation: check for a known MP4 box type in the first box.
	firstType := string(data[4:8])
	validTypes := map[string]bool{"ftyp": true, "moov": true, "mdat": true, "free": true, "skip": true, "wide": true}
	if !validTypes[firstType] {
		return fmt.Errorf("%s does not appear to be a valid MP4 file (first box type: %q)", filePath, firstType)
	}

	xmpPayload := []byte(xmp.BuildDublinCorePacket(meta))

	result, err := insertOrReplaceUUIDBox(data, xmpPayload)
	if err != nil {
		return fmt.Errorf("processing %s: %w", filePath, err)
	}

	tmp, tmpPath, err := rootfile.CreateTemp(root, filepath.Dir(filePath))
	if err != nil {
		return fmt.Errorf("creating temp file: %w", err)
	}

	_, writeErr := tmp.Write(result)
	closeErr := tmp.Close()

	if writeErr != nil {
		_ = root.Remove(tmpPath)
		return fmt.Errorf("writing temp file: %w", writeErr)
	}
	if closeErr != nil {
		_ = root.Remove(tmpPath)
		return fmt.Errorf("closing temp file: %w", closeErr)
	}

	if err := root.Chmod(tmpPath, perm); err != nil {
		_ = root.Remove(tmpPath)
		return fmt.Errorf("chmod temp file: %w", err)
	}

	if err := root.Rename(tmpPath, filePath); err != nil {
		_ = root.Remove(tmpPath)
		return fmt.Errorf("renaming temp file: %w", err)
	}

	return nil
}

// mp4Epoch is the offset in seconds between Unix epoch (1970-01-01) and
// the MP4/QuickTime epoch (1904-01-01).
const mp4Epoch = 2082844800

// SetCreationTime sets the creation and modification timestamps in the
// mvhd, tkhd, and mdhd boxes of an MP4 or MOV file. It writes to a temp
// file and renames over the original on success.
func SetCreationTime(filePath string, t time.Time) error {
	root, err := os.OpenRoot(filepath.Dir(filePath))
	if err != nil {
		return fmt.Errorf("opening media directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	return SetCreationTimeInRoot(root, filepath.Base(filePath), t)
}

// SetCreationTimeInRoot updates metadata without following paths outside root.
func SetCreationTimeInRoot(root *os.Root, filePath string, t time.Time) error {
	mp4Seconds := t.Unix() + mp4Epoch
	if mp4Seconds < 0 {
		return fmt.Errorf("date %v is before MP4 epoch (1904-01-01)", t)
	}
	mp4Time := uint64(mp4Seconds)

	info, err := root.Stat(filePath)
	if err != nil {
		return fmt.Errorf("stat %s: %w", filePath, err)
	}
	perm := info.Mode().Perm()

	in, err := root.Open(filePath)
	if err != nil {
		return fmt.Errorf("opening %s: %w", filePath, err)
	}
	defer func() { _ = in.Close() }()

	out, tmpPath, err := rootfile.CreateTemp(root, filepath.Dir(filePath))
	if err != nil {
		return fmt.Errorf("creating temp file: %w", err)
	}

	w := gomp4.NewWriter(out)

	_, err = gomp4.ReadBoxStructure(in, func(h *gomp4.ReadHandle) (any, error) {
		switch h.BoxInfo.Type {
		case gomp4.BoxTypeMoov(), gomp4.BoxTypeTrak(), gomp4.BoxTypeMdia():
			_, err := w.StartBox(&h.BoxInfo)
			if err != nil {
				return nil, err
			}
			val, err := h.Expand()
			if err != nil {
				return nil, err
			}
			_, err = w.EndBox()
			return val, err

		case gomp4.BoxTypeMvhd():
			return nil, rewriteMvhd(h, w, mp4Time)

		case gomp4.BoxTypeTkhd():
			return nil, rewriteTkhd(h, w, mp4Time)

		case gomp4.BoxTypeMdhd():
			return nil, rewriteMdhd(h, w, mp4Time)

		default:
			return nil, w.CopyBox(in, &h.BoxInfo)
		}
	})

	closeErr := out.Close()

	if err != nil {
		_ = root.Remove(tmpPath)
		return fmt.Errorf("processing MP4: %w", err)
	}
	if closeErr != nil {
		_ = root.Remove(tmpPath)
		return fmt.Errorf("closing temp file: %w", closeErr)
	}

	if err := root.Chmod(tmpPath, perm); err != nil {
		_ = root.Remove(tmpPath)
		return fmt.Errorf("chmod temp file: %w", err)
	}

	if renameErr := root.Rename(tmpPath, filePath); renameErr != nil {
		_ = root.Remove(tmpPath)
		return fmt.Errorf("renaming temp file: %w", renameErr)
	}
	return nil
}

func rewriteMvhd(h *gomp4.ReadHandle, w *gomp4.Writer, mp4Time uint64) error {
	box, _, err := h.ReadPayload()
	if err != nil {
		return err
	}
	mvhd := box.(*gomp4.Mvhd)

	if mvhd.GetVersion() == 0 {
		if mp4Time > math.MaxUint32 {
			return fmt.Errorf("timestamp overflows version 0 mvhd (32-bit)")
		}
		mvhd.CreationTimeV0 = uint32(mp4Time)
		mvhd.ModificationTimeV0 = uint32(mp4Time)
	} else {
		mvhd.CreationTimeV1 = mp4Time
		mvhd.ModificationTimeV1 = mp4Time
	}

	bi, err := w.StartBox(&h.BoxInfo)
	if err != nil {
		return err
	}
	if _, err := gomp4.Marshal(w, mvhd, bi.Context); err != nil {
		return err
	}
	_, err = w.EndBox()
	return err
}

func rewriteTkhd(h *gomp4.ReadHandle, w *gomp4.Writer, mp4Time uint64) error {
	box, _, err := h.ReadPayload()
	if err != nil {
		return err
	}
	tkhd := box.(*gomp4.Tkhd)

	if tkhd.GetVersion() == 0 {
		if mp4Time > math.MaxUint32 {
			return fmt.Errorf("timestamp overflows version 0 tkhd (32-bit)")
		}
		tkhd.CreationTimeV0 = uint32(mp4Time)
		tkhd.ModificationTimeV0 = uint32(mp4Time)
	} else {
		tkhd.CreationTimeV1 = mp4Time
		tkhd.ModificationTimeV1 = mp4Time
	}

	bi, err := w.StartBox(&h.BoxInfo)
	if err != nil {
		return err
	}
	if _, err := gomp4.Marshal(w, tkhd, bi.Context); err != nil {
		return err
	}
	_, err = w.EndBox()
	return err
}

func rewriteMdhd(h *gomp4.ReadHandle, w *gomp4.Writer, mp4Time uint64) error {
	box, _, err := h.ReadPayload()
	if err != nil {
		return err
	}
	mdhd := box.(*gomp4.Mdhd)

	if mdhd.GetVersion() == 0 {
		if mp4Time > math.MaxUint32 {
			return fmt.Errorf("timestamp overflows version 0 mdhd (32-bit)")
		}
		mdhd.CreationTimeV0 = uint32(mp4Time)
		mdhd.ModificationTimeV0 = uint32(mp4Time)
	} else {
		mdhd.CreationTimeV1 = mp4Time
		mdhd.ModificationTimeV1 = mp4Time
	}

	bi, err := w.StartBox(&h.BoxInfo)
	if err != nil {
		return err
	}
	if _, err := gomp4.Marshal(w, mdhd, bi.Context); err != nil {
		return err
	}
	_, err = w.EndBox()
	return err
}
