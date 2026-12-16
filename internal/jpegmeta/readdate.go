package jpegmeta

import (
	"io"
	"os"
	"time"

	"github.com/rwcarlsen/goexif/exif"
)

// ReadDate reads the EXIF DateTimeOriginal from a JPEG file.
// Falls back to DateTime if DateTimeOriginal is not present.
// Returns zero time if the EXIF data is missing or unparseable.
// Returns an error only for file I/O failures.
//
// The returned time reflects the camera's local time (EXIF stores no timezone).
// DateTimeOriginal is parsed as UTC; the DateTime fallback via goexif returns
// local time. Callers comparing against date ranges should use date-only
// granularity to minimize timezone edge effects.
func ReadDate(filePath string) (time.Time, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = f.Close() }()

	x, err := exif.Decode(f)
	if err != nil {
		return time.Time{}, nil
	}

	if date := originalDate(x); !date.IsZero() {
		return date, nil
	}

	// Fallback to DateTime
	t, err := x.DateTime()
	if err != nil {
		return time.Time{}, nil
	}

	return t, nil
}

// ReadOriginalDate reads the JPEG's EXIF capture timestamp, interpreted as UTC. It ignores the EXIF modification date.
func ReadOriginalDate(r io.Reader) time.Time {
	x, err := exif.Decode(r)
	if err != nil {
		return time.Time{}
	}
	return originalDate(x)
}

func originalDate(x *exif.Exif) time.Time {
	tag, err := x.Get(exif.DateTimeOriginal)
	if err != nil {
		return time.Time{}
	}
	value, err := tag.StringVal()
	if err != nil {
		return time.Time{}
	}
	date, _ := time.Parse("2006:01:02 15:04:05", value)
	return date
}
