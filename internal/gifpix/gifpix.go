// Package gifpix holds the pixel-level rules the encoder and the optimizer have to
// agree on: which images are valid frames, how many bits a frame's pixels are coded at,
// and its pixel data.
//
// The optimizer chooses between candidate frames by compressing them, so it must code
// pixels the way the encoder will. A frame coded at 4 bits per literal compresses very
// differently from the same frame at 8.
package gifpix

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"math/bits"
)

// maxColors is the most entries a GIF color table can have.
const maxColors = 256

// Validate returns an error if pm is malformed: nil, without a valid palette, or with
// pixel data that does not fill its bounds or refers to colors it does not have. An
// image with empty bounds is valid. gif.DecodeAll never returns a malformed image, but
// one built by hand can be.
func Validate(pm *image.Paletted) error {
	if pm == nil {
		return errors.New("image is nil")
	}
	if len(pm.Palette) == 0 {
		return errors.New("palette is empty")
	}
	if err := ValidatePalette(pm.Palette); err != nil {
		return err
	}
	b := pm.Bounds()
	if b.Empty() {
		return nil
	}
	dx, dy := b.Dx(), b.Dy()
	// Compared by division, because the product can overflow.
	if pm.Stride < dx || len(pm.Pix) < dx || (len(pm.Pix)-dx)/pm.Stride < dy-1 {
		return fmt.Errorf("%d bytes of pixels with stride %d do not fill %dx%d", len(pm.Pix), pm.Stride, dx, dy)
	}
	if n := len(pm.Palette); n < maxColors {
		if i := maxIndex(pm); i >= n {
			return fmt.Errorf("pixel index %d is outside the %d-color palette", i, n)
		}
	}
	return nil
}

// ValidatePalette returns an error if p cannot be written as a color table.
func ValidatePalette(p color.Palette) error {
	if len(p) > maxColors {
		return fmt.Errorf("palette has %d colors, more than %d", len(p), maxColors)
	}
	for i, c := range p {
		if c == nil {
			return fmt.Errorf("palette entry %d is nil", i)
		}
	}
	return nil
}

// LitWidth returns the LZW literal width a frame is coded at: enough bits for the
// largest pixel index the frame actually uses, never more than its palette needs, and
// at least the 2 the format requires.
//
// Using the largest index rather than the palette size means a frame that uses only
// the first few entries of a 256-color palette is coded at 3 or 4 bits, not 8.
func LitWidth(pm *image.Paletted) int {
	// The palette size is the upper bound.
	width := bitsFor(len(pm.Palette))
	b := pm.Bounds()
	if b.Empty() {
		return max(width, 2)
	}
	// All the indices combined have the same highest bit as the largest one.
	var used byte
	for y := b.Min.Y; y < b.Max.Y && bits.Len8(used) < width; y++ {
		for _, v := range pm.Pix[pm.PixOffset(b.Min.X, y):][:b.Dx()] {
			used |= v
		}
	}
	return max(min(bits.Len8(used), width), 2)
}

// Pix returns the frame's pixel indices as one contiguous slice, without the padding a
// sub-image leaves at the end of each row. The frame's own slice is returned when it is
// already contiguous.
func Pix(pm *image.Paletted) []byte {
	b := pm.Bounds()
	dx, dy := b.Dx(), b.Dy()
	if dx == 0 || dy == 0 {
		return nil
	}
	if pm.Stride == dx {
		off := pm.PixOffset(b.Min.X, b.Min.Y)
		return pm.Pix[off : off+dx*dy]
	}
	out := make([]byte, 0, dx*dy)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		off := pm.PixOffset(b.Min.X, y)
		out = append(out, pm.Pix[off:off+dx]...)
	}
	return out
}

// maxIndex returns the largest palette index used by the frame.
func maxIndex(pm *image.Paletted) int {
	b := pm.Bounds()
	dx := b.Dx()
	maxIdx := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		off := pm.PixOffset(b.Min.X, y)
		for _, v := range pm.Pix[off : off+dx] {
			if int(v) > maxIdx {
				maxIdx = int(v)
			}
		}
	}
	return maxIdx
}

// bitsFor returns how many bits are needed to hold the values 0..n-1.
func bitsFor(n int) int {
	if n < 2 {
		return 0
	}
	return bits.Len(uint(n - 1))
}
