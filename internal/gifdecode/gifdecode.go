// Package gifdecode decodes GIF files for the rest of this module. It wraps image/gif,
// adding a pixel limit and correcting the disposal methods that package misreads.
package gifdecode

import (
	"bytes"
	"image"
	"image/gif"

	"samuelks.com/gifopt/internal/giflimit"
)

// Decode is gif.DecodeAll for a file in memory. It returns giflimit.ErrTooManyPixels,
// wrapped, before decoding a file over maxPixels; 0 or less means no limit.
//
// A frame's disposal method comes from its graphic control extension, which is
// optional. For a frame without one, image/gif reports the previous frame's method,
// where browsers use none. Decode reports 0, the unspecified method.
func Decode(data []byte, maxPixels int) (*gif.GIF, error) {
	bounds, hasControl := scan(data)
	if err := giflimit.Check(bounds, maxPixels); err != nil {
		return nil, err
	}
	g, err := gif.DecodeAll(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	for i := range min(len(g.Disposal), len(hasControl)) {
		if !hasControl[i] {
			g.Disposal[i] = 0
		}
	}
	return g, nil
}

// scan returns the bounds of every frame in a GIF file, without decompressing any, and
// whether each has a graphic control extension.
//
// It walks the blocks exactly as image/gif does, so it reports every frame that
// gif.DecodeAll would allocate. It stops at the first thing that decoder would reject,
// and leaves reporting the error to it.
func scan(data []byte) (bounds []image.Rectangle, hasControl []bool) {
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
		return nil, nil
	}
	r.skipColorTable(header[fieldsOffset])

	var control bool // whether an extension is waiting for its frame
	for !r.failed {
		switch r.byte() {
		case extension:
			switch r.byte() {
			case plainText:
				r.next(13)
				r.skipSubBlocks()
			case graphicControl:
				r.next(6)
				control = true
			case comment:
				r.skipSubBlocks()
			case application:
				r.next(int(r.byte()))
				r.skipSubBlocks()
			default:
				return bounds, hasControl
			}
		case imageDescriptor:
			d := r.next(9)
			if d == nil {
				return bounds, hasControl
			}
			u16 := func(i int) int { return int(d[i]) | int(d[i+1])<<8 }
			x, y := u16(0), u16(2)
			bounds = append(bounds, image.Rect(x, y, x+u16(4), y+u16(6)))
			hasControl = append(hasControl, control)
			control = false
			r.skipColorTable(d[8])
			r.next(1) // LZW minimum code size
			r.skipSubBlocks()
		default: // the trailer, or something invalid
			return bounds, hasControl
		}
	}
	return bounds, hasControl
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
