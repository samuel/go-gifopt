package giflimit_test

import (
	"errors"
	"image"
	"math"
	"testing"

	"samuelks.com/gifopt/internal/giflimit"
)

func TestCheck(t *testing.T) {
	corners := []image.Rectangle{image.Rect(0, 0, 1, 1), image.Rect(99, 99, 100, 100)}
	stacked := []image.Rectangle{image.Rect(0, 0, 10, 10), image.Rect(0, 0, 10, 10)}
	for _, tc := range []struct {
		name   string
		frames []image.Rectangle
		limit  int
		ok     bool
	}{
		{"no limit", stacked, 0, true},
		{"negative is no limit", stacked, -1, true},
		{"total at the limit", stacked, 200, true},
		{"total over the limit", stacked, 199, false},
		{"span at the limit", corners, 10000, true},
		{"span over the limit", corners, 9999, false},
		{"no frames", nil, 1, true},
		{"overflow", []image.Rectangle{image.Rect(0, 0, math.MaxInt, math.MaxInt)}, math.MaxInt, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := giflimit.Check(tc.frames, tc.limit)
			if tc.ok && err != nil {
				t.Errorf("rejected: %v", err)
			}
			if !tc.ok && !errors.Is(err, giflimit.ErrTooManyPixels) {
				t.Errorf("got %v, want ErrTooManyPixels", err)
			}
		})
	}
}
