// Package giflimit measures how many pixels a GIF makes a program hold, so that one
// too large can be refused before memory is allocated for it.
package giflimit

import (
	"errors"
	"fmt"
	"image"
	"math"
)

// ErrTooManyPixels is returned, wrapped, for a GIF over the limit.
var ErrTooManyPixels = errors.New("too many pixels")

// Check returns an error if frames with the given bounds hold more than limit pixels,
// counted over all of them or, when larger, as the rectangle they span. A limit of 0 or
// less allows everything.
func Check(frames []image.Rectangle, limit int) error {
	if limit <= 0 {
		return nil
	}
	var (
		total uint64
		span  image.Rectangle
	)
	for _, r := range frames {
		total = addSaturated(total, area(r))
		span = span.Union(r)
	}
	if n := max(total, area(span)); n > uint64(limit) {
		return fmt.Errorf("%w: %d, over the limit of %d", ErrTooManyPixels, n, limit)
	}
	return nil
}

func area(r image.Rectangle) uint64 {
	if r.Empty() {
		return 0
	}
	w, h := uint64(r.Dx()), uint64(r.Dy())
	if w > math.MaxUint64/h {
		return math.MaxUint64
	}
	return w * h
}

func addSaturated(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}

// Frames returns the bounds of every frame in a GIF file without decompressing any.
//
// It walks the blocks exactly as image/gif does, so it reports every frame that
// gif.DecodeAll would allocate. It stops at the first thing that decoder would reject,
// and leaves reporting the error to it.
func Frames(data []byte) []image.Rectangle {
	const (
		headerSize   = 13
		fieldsOffset = 10

		extension       = 0x21
		imageDescriptor = 0x2C

		plainText      = 0x01
		graphicControl = 0xF9
		comment        = 0xFE
		application    = 0xFF
	)

	r := reader{data: data}
	header := r.next(headerSize)
	if header == nil {
		return nil
	}
	r.skipColorTable(header[fieldsOffset])

	var frames []image.Rectangle
	for !r.failed {
		switch r.byte() {
		case extension:
			switch r.byte() {
			case plainText:
				r.next(13)
				r.skipSubBlocks()
			case graphicControl:
				r.next(6)
			case comment:
				r.skipSubBlocks()
			case application:
				r.next(int(r.byte()))
				r.skipSubBlocks()
			default:
				return frames
			}
		case imageDescriptor:
			d := r.next(9)
			if d == nil {
				return frames
			}
			u16 := func(i int) int { return int(d[i]) | int(d[i+1])<<8 }
			x, y := u16(0), u16(2)
			frames = append(frames, image.Rect(x, y, x+u16(4), y+u16(6)))
			r.skipColorTable(d[8])
			r.next(1) // LZW minimum code size
			r.skipSubBlocks()
		default: // the trailer, or something invalid
			return frames
		}
	}
	return frames
}

// reader steps through a file. Reading past the end sets failed, and every read after
// that returns nothing.
type reader struct {
	data   []byte
	failed bool
}

// next returns the next n bytes, or nil if there are fewer.
func (r *reader) next(n int) []byte {
	if r.failed || n > len(r.data) {
		r.failed = true
		return nil
	}
	b := r.data[:n]
	r.data = r.data[n:]
	return b
}

// byte returns the next byte, or 0 at the end of the file.
func (r *reader) byte() byte {
	if b := r.next(1); b != nil {
		return b[0]
	}
	return 0
}

// skipColorTable skips the color table that a packed fields byte declares, if any.
func (r *reader) skipColorTable(fields byte) {
	const present, sizeMask = 0x80, 0x07
	if fields&present != 0 {
		r.next(3 << (1 + fields&sizeMask))
	}
}

// skipSubBlocks skips data sub-blocks up to and including their terminator.
func (r *reader) skipSubBlocks() {
	for !r.failed {
		n := r.byte()
		if n == 0 {
			return
		}
		r.next(int(n))
	}
}
