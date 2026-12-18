package media

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestPayloadHash(t *testing.T) {
	// Each fixture has a replaceable metadata byte and a media byte.
	for name, sample := range map[string]string{
		"jpeg": "\xff\xd8\xff\xe1\x00\x03!\xff\xda\x00\x02@\xff\xd9",
		"png":  "\x89PNG\r\n\x1a\n\x00\x00\x00\x01tEXt!aaaa\x00\x00\x00\x01IDAT@bbbb",
		"webp": "RIFF\x18\x00\x00\x00WEBPEXIF\x01\x00\x00\x00!\x00VP8L\x01\x00\x00\x00@\x00",
		"avi":  "RIFF\x1c\x00\x00\x00AVI JUNK\x01\x00\x00\x00!\x00LIST\x05\x00\x00\x00movi@\x00",
		"mp4":  "\x00\x00\x00\x09free!\x00\x00\x00\x01mdat\x00\x00\x00\x00\x00\x00\x00\x11@",
		"mov":  "\x00\x00\x00\x09free!\x00\x00\x00\x00mdat@",
		"heic": "\x00\x00\x00\x0dftypheic!\x00\x00\x00\x09mdat@",
		"mkv":  "\x1aE\xdf\xa3\x81!\x18\x53\x80\x67\xff\x1f\x43\xb6\x75\x81@",
		"gif":  "GIF89a\x01\x00\x01\x00\x00\x00\x00\x21\xfe\x01#\x00\x2c\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x01@\x00\x3b",
		"tiff": "II*\x00\x08\x00\x00\x00\x02\x00\x11\x01\x04\x00\x01\x00\x00\x00\x27\x00\x00\x00\x17\x01\x04\x00\x01\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00!@",
	} {
		t.Run(name, func(t *testing.T) {
			hash := func(data string) string {
				t.Helper()
				key, err := PayloadHash(t.Context(), strings.NewReader(data), int64(len(data)))
				if err != nil || key == "" {
					t.Fatalf("missing hash: %v", err)
				}
				return key
			}
			key := hash(sample)
			meta := "!"
			if name == "gif" {
				meta = "#"
			}
			if key != hash(strings.Replace(sample, meta, "?", 1)) {
				t.Fatal("metadata changed hash")
			}
			if key == hash(strings.Replace(sample, "@", "$", 1)) {
				t.Fatal("media change went undetected")
			}
		})
	}
}

func TestPayloadHashRejectsTruncatedAndCanceledReads(t *testing.T) {
	data := "\x00\x00\x00\xffmdatshort"
	if key, err := PayloadHash(t.Context(), strings.NewReader(data), int64(len(data))); key != "" || err == nil {
		t.Fatal("accepted truncated box")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := PayloadHash(ctx, strings.NewReader(data), int64(len(data))); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}
