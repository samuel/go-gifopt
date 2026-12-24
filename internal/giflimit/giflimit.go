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
