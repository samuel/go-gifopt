package frames

import (
	"image"
	"math"

	"samuelks.com/gifopt/internal/gifpix"
)

const (
	lzwTableSize = 4 * (1 << 12) // four slots per possible code, so probes are short
	lzwTableMask = lzwTableSize - 1
	lzwMaxCode   = 1<<12 - 1
)

// lzwSizer finds how many bytes pixels take once compressed, without producing them.
// It counts exactly what compress/lzw writes.
//
// That is an estimate of what gifenc writes: compress/lzw is plain greedy, and
// sub-block length bytes aren't counted. What matters is that candidates are compared on
// equal terms.
type lzwSizer struct {
	// table is a hash table of the dictionary. A slot holds a 20-bit key, the code of a
	// string and the byte that extends it, above the 12-bit code for the result. No
	// string has code 0, so 0 is an empty slot.
	table [lzwTableSize]uint32
}

// size returns the compressed size of pix at the given literal width, or false as soon
// as it is known to be limit() or more. The limit can go down in the meantime. It is
// read each time the dictionary fills up, and at the end.
func (s *lzwSizer) size(pix []byte, litWidth int, limit func() int) (int, bool) {
	maxBits := bitsBelow(limit())
	clear(s.table[:])

	clearCode := uint32(1) << litWidth
	width := litWidth + 1
	hi := clearCode + 1 // the last code assigned
	overflow := clearCode << 1
	bits := width // the clear code that starts the data

	if len(pix) > 0 {
		code := uint32(pix[0])
	pixels:
		for _, x := range pix[1:] {
			key := code<<8 | uint32(x)
			slot := (key>>12 ^ key) & lzwTableMask
			for {
				entry := s.table[slot]
				if entry == 0 {
					break
				}
				if entry>>12 == key {
					code = entry & lzwMaxCode
					continue pixels
				}
				slot = (slot + 1) & lzwTableMask
			}

			// The string is not in the dictionary: write its prefix and add it.
			bits += width
			if bits > maxBits {
				return 0, false
			}
			code = uint32(x)
			hi++
			if hi == overflow {
				width++
				overflow <<= 1
			}
			if hi == lzwMaxCode {
				bits += width // a clear code
				clear(s.table[:])
				width, hi, overflow = litWidth+1, clearCode+1, clearCode<<1
				maxBits = bitsBelow(limit())
				continue
			}
			s.table[slot] = key<<12 | hi
		}

		bits += width
		hi++
		if hi == overflow {
			width++
		}
		if hi == lzwMaxCode {
			bits += width // a clear code
			width = litWidth + 1
		}
	}
	bits += width // the end code

	if bits > bitsBelow(limit()) {
		return 0, false
	}
	return (bits + 7) / 8, true
}

// bitsBelow returns the most bits that take fewer than size bytes.
func bitsBelow(size int) int {
	if size > math.MaxInt/8 {
		return math.MaxInt
	}
	return (size - 1) * 8
}

// imageSize is size for an image, coded the way gifenc will code it.
func (s *lzwSizer) imageSize(im *image.Paletted, limit func() int) (int, bool) {
	return s.size(gifpix.Pix(im), gifpix.LitWidth(im), limit)
}
