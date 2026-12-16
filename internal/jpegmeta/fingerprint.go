package jpegmeta

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
)

// FingerprintWithoutXMP identifies a JPEG after ignoring the XMP segments that
// the Takeout importer may have rewritten. EXIF and image bytes remain part of
// the fingerprint.
func FingerprintWithoutXMP(ctx context.Context, src io.Reader) (string, error) {
	h := sha256.New()
	r := bufio.NewReader(jpegContextReader{ctx: ctx, src: src})
	var marker [2]byte
	if _, err := io.ReadFull(r, marker[:]); err != nil {
		return "", err
	}
	if marker != [2]byte{0xff, 0xd8} {
		return "", fmt.Errorf("missing JPEG start marker")
	}
	_, _ = h.Write(marker[:])

	for {
		// Copy the entire scan data after SOS, and any trailing bytes after EOI.
		// The importer can append XMP after EOI on a JPEG with no scan segment.
		_, err := io.ReadFull(r, marker[:])
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if marker == [2]byte{0xff, 0xd9} {
			_, _ = h.Write(marker[:])
			continue
		}
		if marker[0] != 0xff || marker[1] == 0xda {
			_, _ = h.Write(marker[:])
			if _, err := io.Copy(h, r); err != nil {
				return "", err
			}
			break
		}

		var length [2]byte
		if _, err := io.ReadFull(r, length[:]); err != nil {
			return "", err
		}
		n := int(binary.BigEndian.Uint16(length[:])) - 2
		if n < 0 {
			return "", fmt.Errorf("invalid JPEG segment length")
		}
		if marker[1] == 0xe1 && n >= len(xmpNamespace) {
			prefix, err := r.Peek(len(xmpNamespace))
			if err != nil {
				return "", err
			}
			if strings.HasPrefix(string(prefix), xmpNamespace) {
				if _, err := io.CopyN(io.Discard, r, int64(n)); err != nil {
					return "", err
				}
				continue
			}
		}
		_, _ = h.Write(marker[:])
		_, _ = h.Write(length[:])
		if _, err := io.CopyN(h, r, int64(n)); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type jpegContextReader struct {
	ctx context.Context
	src io.Reader
}

func (r jpegContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}
