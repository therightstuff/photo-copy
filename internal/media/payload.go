package media

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"io"
)

// PayloadHash identifies encoded media for duplicate review, ignoring container
// metadata. An empty hash means no recognized payload was found.
func PayloadHash(ctx context.Context, file io.ReaderAt, size int64) (string, error) {
	p := payload{ctx: ctx, file: file, size: size, h: sha256.New()}
	var header [12]byte
	if err := p.read(0, header[:]); err != nil {
		return "", err
	}
	var err error
	switch {
	case header[0] == 0xff && header[1] == 0xd8:
		err = p.jpeg()
	case string(header[:8]) == "\x89PNG\r\n\x1a\n":
		err = p.chunks("png", 8)
	case string(header[:4]) == "RIFF":
		err = p.chunks(string(header[8:]), 12)
	case string(header[:3]) == "GIF":
		err = p.gif(header[10])
	case string(header[:4]) == "II*\x00" || string(header[:4]) == "MM\x00*":
		err = p.tiff(header)
	case string(header[:4]) == "\x1aE\xdf\xa3":
		err = p.matroska()
	default:
		err = p.chunks("bmff", 0)
	}
	if err != nil || !p.found {
		return "", err
	}
	return hex.EncodeToString(p.h.Sum(nil)), nil
}

type payload struct {
	ctx   context.Context
	file  io.ReaderAt
	size  int64
	h     hash.Hash
	found bool
	buf   []byte
}

func (p *payload) read(pos int64, b []byte) error {
	if err := p.ctx.Err(); err != nil {
		return err
	}
	if pos < 0 || int64(len(b)) > p.size-pos {
		return io.ErrUnexpectedEOF
	}
	_, err := p.file.ReadAt(b, pos)
	return err
}

func (p *payload) add(pos, n int64) error {
	if n <= 0 || pos < 0 || n > p.size-pos {
		return io.ErrUnexpectedEOF
	}
	if p.buf == nil {
		p.buf = make([]byte, 64<<10)
	}
	for n > 0 {
		b := p.buf[:min(n, int64(len(p.buf)))]
		if err := p.read(pos, b); err != nil {
			return err
		}
		_, _ = p.h.Write(b)
		pos += int64(len(b))
		n -= int64(len(b))
	}
	p.found = true
	return nil
}

// Keep JPEG coding tables and scans, skipping APP and comment segments.
func (p *payload) jpeg() error {
	var b [4]byte
	for pos := int64(2); pos < p.size; {
		if err := p.read(pos, b[:]); err != nil {
			return err
		}
		if b[0] != 0xff {
			return io.ErrUnexpectedEOF
		}
		if b[1] == 0xda {
			return p.add(pos, p.size-pos)
		}
		n := int64(binary.BigEndian.Uint16(b[2:])) + 2
		if n < 4 {
			return io.ErrUnexpectedEOF
		}
		if (b[1] < 0xe0 || b[1] > 0xef) && b[1] != 0xfe {
			if err := p.add(pos, n); err != nil {
				return err
			}
		}
		pos += n
	}
	return io.ErrUnexpectedEOF
}

// PNG, RIFF and ISO base media files all carry length-delimited chunks.
// Hash media data in file order, including all audio/video tracks.
func (p *payload) chunks(format string, pos int64) error {
	var b [12]byte
	var hasData bool
	for pos < p.size {
		if err := p.read(pos, b[:8]); err != nil {
			return err
		}
		tag := string(b[4:8])
		n := int64(binary.BigEndian.Uint32(b[:4]))
		pos += 8
		var pad int64
		var keep bool
		switch format {
		case "bmff":
			switch n {
			case 0:
				n = p.size - pos
			case 1:
				if err := p.read(pos, b[:8]); err != nil {
					return err
				}
				pos += 8
				n = int64(binary.BigEndian.Uint64(b[:8])) - 16
			default:
				n -= 8
			}
			keep = tag == "mdat"
		case "png":
			pad = 4
			keep = tag == "IHDR" || tag == "PLTE" || tag == "IDAT" || tag == "tRNS" || tag == "fcTL" || tag == "fdAT"
		case "AVI ", "WEBP":
			tag = string(b[:4])
			n = int64(binary.LittleEndian.Uint32(b[4:8]))
			pad = n % 2
			keep = tag == "VP8 " || tag == "VP8L" || tag == "ALPH" || tag == "ANMF"
			if tag == "LIST" && n >= 4 {
				if err := p.read(pos, b[8:]); err != nil {
					return err
				}
				keep = string(b[8:]) == "movi"
			}
		default:
			return nil
		}
		if n < 0 || n > p.size-pos-pad {
			return io.ErrUnexpectedEOF
		}
		if keep && n > 0 {
			if format != "png" || tag == "IDAT" {
				hasData = true
			}
			if err := p.add(pos, n); err != nil {
				return err
			}
		}
		pos += n + pad
	}
	p.found = hasData
	return nil
}

// GIF image descriptors and their compressed sub-blocks include every frame.
// Skip comments and application extensions, retaining frame control data.
func (p *payload) gif(flags byte) error {
	table := func(f byte) int64 {
		if f&128 == 0 {
			return 0
		}
		return 6 << (f & 7)
	}
	pos := 13 + table(flags)
	var b [10]byte
	frames := false
	for pos < p.size {
		if err := p.read(pos, b[:1]); err != nil {
			return err
		}
		start := pos
		keep := true
		switch b[0] {
		case 0x3b:
			if !frames {
				return io.ErrUnexpectedEOF
			}
			return nil
		case 0x21:
			if err := p.read(pos+1, b[:1]); err != nil {
				return err
			}
			keep = b[0] == 0xf9
			pos += 2
		case 0x2c:
			if err := p.read(pos, b[:]); err != nil {
				return err
			}
			if !frames && table(flags) > 0 {
				if err := p.add(13, table(flags)); err != nil {
					return err
				}
			}
			frames = true
			pos += 11 + table(b[9])
		default:
			return io.ErrUnexpectedEOF
		}
		for {
			if err := p.read(pos, b[:1]); err != nil {
				return err
			}
			pos += 1 + int64(b[0])
			if b[0] == 0 {
				break
			}
		}
		if keep {
			if err := p.add(start, pos-start); err != nil {
				return err
			}
		}
	}
	return io.ErrUnexpectedEOF
}

// Matroska segment children have variable-length IDs and sizes. Clusters
// contain the encoded blocks, while tags and indexing live alongside them.
func (p *payload) matroska() error {
	var pos int64
	vint := func(id bool) (int64, error) {
		var b [8]byte
		if err := p.read(pos, b[:1]); err != nil {
			return 0, err
		}
		if b[0] == 0 {
			return 0, io.ErrUnexpectedEOF
		}
		mask := byte(128)
		n := 1
		for b[0]&mask == 0 {
			mask >>= 1
			n++
		}
		if err := p.read(pos, b[:n]); err != nil {
			return 0, err
		}
		pos += int64(n)
		if !id {
			b[0] &^= mask
		}
		var value int64
		for _, v := range b[:n] {
			value = value<<8 | int64(v)
		}
		if !id && value == (1<<(7*n))-1 {
			value = p.size - pos
		}
		return value, nil
	}
	for pos < p.size {
		id, err := vint(true)
		if err != nil {
			return err
		}
		n, err := vint(false)
		if err != nil {
			return err
		}
		if n > p.size-pos {
			return io.ErrUnexpectedEOF
		}
		if id == 0x18538067 {
			continue
		} // Enter Segment.
		if id == 0x1f43b675 {
			if err := p.add(pos, n); err != nil {
				return err
			}
		}
		pos += n
	}
	return nil
}

// Classic TIFF stores compressed pixels in strips or tiles referenced by
// each page's directory. Bound total reads even with cyclic or aliased tags.
func (p *payload) tiff(header [12]byte) error {
	var order binary.ByteOrder = binary.LittleEndian
	if header[0] == 'M' {
		order = binary.BigEndian
	}
	var b [12]byte
	budget := p.size
	for pos := int64(order.Uint32(header[4:])); pos != 0; {
		if err := p.read(pos, b[:2]); err != nil {
			return err
		}
		count := int(order.Uint16(b[:2]))
		pos += 2
		budget -= int64(6 + 12*count)
		if budget < 0 {
			return io.ErrUnexpectedEOF
		}
		var offsets, lengths []int64
		for range count {
			if err := p.read(pos, b[:]); err != nil {
				return err
			}
			pos += 12
			tag := order.Uint16(b[:])
			if tag != 273 && tag != 279 && tag != 324 && tag != 325 {
				continue
			}
			width := 2
			switch order.Uint16(b[2:]) {
			case 3:
			case 4:
				width = 4
			default:
				return io.ErrUnexpectedEOF
			}
			n := order.Uint32(b[4:])
			if n == 0 || n > 1<<20 {
				return io.ErrUnexpectedEOF
			}
			data := b[8:]
			if size := int(n) * width; size > 4 {
				budget -= int64(size)
				if budget < 0 {
					return io.ErrUnexpectedEOF
				}
				data = make([]byte, size)
				if err := p.read(int64(order.Uint32(b[8:])), data); err != nil {
					return err
				}
			}
			values := make([]int64, n)
			for i := range values {
				if width == 2 {
					values[i] = int64(order.Uint16(data))
				} else {
					values[i] = int64(order.Uint32(data))
				}
				data = data[width:]
			}
			if tag == 273 || tag == 324 {
				offsets = values
			} else {
				lengths = values
			}
		}
		if len(offsets) == 0 || len(offsets) != len(lengths) {
			return io.ErrUnexpectedEOF
		}
		for i, offset := range offsets {
			budget -= lengths[i]
			if budget < 0 {
				return io.ErrUnexpectedEOF
			}
			if err := p.add(offset, lengths[i]); err != nil {
				return err
			}
		}
		if err := p.read(pos, b[:4]); err != nil {
			return err
		}
		pos = int64(order.Uint32(b[:4]))
	}
	return nil
}
