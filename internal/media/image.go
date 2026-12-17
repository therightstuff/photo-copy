package media

import (
	"io"
	"path/filepath"
	"strings"
)

// ImageName corrects JPEG filenames for known non-JPEG image signatures.
// Unknown or incomplete headers must still go through normal JPEG validation.
func ImageName(name string, r io.Reader) string {
	ext := filepath.Ext(name)
	if !strings.EqualFold(ext, ".jpg") && !strings.EqualFold(ext, ".jpeg") {
		return name
	}
	var header [12]byte
	n, err := io.ReadFull(r, header[:])
	if err != nil && n < 8 {
		return name
	}
	base := strings.TrimSuffix(name, ext)
	switch {
	case string(header[:8]) == "\x89PNG\r\n\x1a\n":
		return base + ".png"
	case string(header[:4]) == "RIFF" && string(header[8:]) == "WEBP":
		return base + ".webp"
	case string(header[4:]) == "ftypheic" || string(header[4:]) == "ftypheix":
		return base + ".heic"
	}
	return name
}
