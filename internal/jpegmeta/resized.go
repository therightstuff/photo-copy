package jpegmeta

import (
	"context"
	"image"
	"image/jpeg"
	"io"
)

// ResizedIndex compares smaller album copies to larger originals in that album.
// It is deliberately separate from exact pixel matching across the library.
type ResizedIndex map[string][]*preview

const grid = 64

type preview struct {
	id   string
	size image.Point
	rgb  [grid * grid * 3]byte
}

// Add stores a small, detailed reference image for an album.
func (p ResizedIndex) Add(ctx context.Context, album, id string, r io.ReadSeeker) {
	if album == "" {
		return
	}
	if sample := readPreview(ctx, r, nil); sample != nil {
		sample.id = id
		p[album] = append(p[album], sample)
	}
}

// Match returns smaller copies with closely matching color and detail.
func (p ResizedIndex) Match(ctx context.Context, album string, r io.ReadSeeker) []string {
	refs := p[album]
	if len(refs) == 0 {
		return nil
	}
	sample := readPreview(ctx, r, refs)
	if sample == nil {
		return nil
	}
	var ids []string
	for i := range refs {
		if refs[i].smallerThan(sample.size) && refs[i].similar(sample) {
			ids = append(ids, refs[i].id)
		}
	}
	return ids
}

func (p *preview) smallerThan(size image.Point) bool {
	// Allow one pixel of rounding along the smaller image's long edge.
	delta := int64(p.size.X)*int64(size.Y) - int64(p.size.Y)*int64(size.X)
	limit := int64(min(size.X, size.Y))
	return p.size.X < size.X && p.size.Y < size.Y && delta >= -limit && delta <= limit
}

func (p *preview) similar(other *preview) bool {
	// On an 8-bit scale allow RMS error up to 3, rejecting localized edits
	// even if the rest of the frame matches perfectly.
	sum := 0
	for i, v := range p.rgb {
		d := int(v) - int(other.rgb[i])
		sum += d * d
		if d < -20 || d > 20 || sum > 9*len(p.rgb) {
			return false
		}
	}
	return true
}

func readPreview(ctx context.Context, r io.ReadSeeker, refs []*preview) *preview {
	src := jpegContextReader{ctx: ctx, src: r}
	cfg, err := jpeg.DecodeConfig(io.LimitReader(src, 1<<20))
	if err != nil || min(cfg.Width, cfg.Height) < grid*2 || int64(cfg.Width)*int64(cfg.Height) > 32_000_000 {
		return nil
	}
	size := image.Pt(cfg.Width, cfg.Height)
	if refs != nil {
		wanted := false
		for i := range refs {
			if refs[i].smallerThan(size) {
				wanted = true
				break
			}
		}
		if !wanted {
			return nil
		}
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil
	}
	img, err := jpeg.Decode(src)
	if err != nil {
		return nil
	}
	// Use the concrete color types to avoid boxing each pixel of a large image.
	colors, _ := img.(*image.YCbCr)
	gray, _ := img.(*image.Gray)
	if colors == nil && gray == nil {
		return nil
	}
	p := &preview{size: size}
	// Average RGB in normalized cells so that JPEG noise and rounding
	// at different resolutions have little effect.
	var sums [grid * grid * 3]uint64
	var counts [grid * grid]uint64
	for y := 0; y < size.Y; y++ {
		if ctx.Err() != nil {
			return nil
		}
		row := (2*y + 1) * grid / (2 * size.Y) * grid
		for x := 0; x < size.X; x++ {
			k := row + (2*x+1)*grid/(2*size.X)
			var r, g, b uint32
			if colors != nil {
				r, g, b, _ = colors.YCbCrAt(x, y).RGBA()
			} else {
				r, g, b, _ = gray.GrayAt(x, y).RGBA()
			}
			counts[k]++
			sums[k*3] += uint64(r)
			sums[k*3+1] += uint64(g)
			sums[k*3+2] += uint64(b)
		}
	}
	edges := 0
	for i, sum := range sums {
		p.rgb[i] = byte(sum / (257 * counts[i/3]))
		if (i/3)%grid != 0 {
			diff := int(p.rgb[i]) - int(p.rgb[i-3])
			if diff < -12 || diff > 12 {
				edges++
			}
		}
	}
	if edges < len(p.rgb)/10 {
		return nil
	}
	return p
}
