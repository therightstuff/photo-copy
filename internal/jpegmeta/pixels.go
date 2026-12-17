package jpegmeta

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/jpeg"
	"io"
)

// PixelIndex matches undated JPEGs to the same decoded image in other encodings.
// Dimensions are only a prefilter. Every decoded sample must match.
type PixelIndex map[image.Point]map[[32]byte][]string

// Add indexes one undated JPEG by catalog ID. Invalid images remain unresolved.
func (p PixelIndex) Add(ctx context.Context, r io.Reader, id string) {
	size, sum, ok := pixelKey(ctx, r, nil)
	if !ok {
		return
	}
	if p[size] == nil {
		p[size] = make(map[[32]byte][]string)
	}
	p[size][sum] = append(p[size][sum], id)
}

// Match returns all indexed copies with identical pixels.
func (p PixelIndex) Match(ctx context.Context, r io.Reader) []string {
	size, sum, ok := pixelKey(ctx, r, p)
	if !ok {
		return nil
	}
	return p[size][sum]
}

func pixelKey(ctx context.Context, r io.Reader, wanted PixelIndex) (image.Point, [32]byte, bool) {
	var header bytes.Buffer
	var empty [32]byte
	src := jpegContextReader{ctx: ctx, src: r}
	// Bound both header buffering and image allocation for untrusted archives.
	cfg, err := jpeg.DecodeConfig(io.TeeReader(io.LimitReader(src, 1<<20), &header))
	size := image.Pt(cfg.Width, cfg.Height)
	if err != nil || int64(cfg.Width)*int64(cfg.Height) > 32_000_000 || wanted != nil && wanted[size] == nil {
		return size, empty, false
	}
	img, err := jpeg.Decode(io.MultiReader(&header, src))
	if err != nil {
		return size, empty, false
	}
	h := sha256.New()
	// Progressive and sequential images can have different padding at the
	// right and bottom edges. Hash only samples inside the visible bounds.
	switch m := img.(type) {
	case *image.YCbCr:
		_, _ = fmt.Fprintf(h, "YCbCr:%d:", m.SubsampleRatio)
		for y := 0; y < size.Y; y++ {
			if ctx.Err() != nil {
				return size, empty, false
			}
			start := m.YOffset(0, y)
			_, _ = h.Write(m.Y[start : start+size.X])
			first, last := m.COffset(0, y), m.COffset(size.X-1, y)+1
			_, _ = h.Write(m.Cb[first:last])
			_, _ = h.Write(m.Cr[first:last])
		}
	case *image.Gray:
		for y := 0; y < size.Y; y++ {
			if ctx.Err() != nil {
				return size, empty, false
			}
			start := m.PixOffset(0, y)
			_, _ = h.Write(m.Pix[start : start+size.X])
		}
	default:
		return size, empty, false
	}
	return size, [32]byte(h.Sum(nil)), true
}
