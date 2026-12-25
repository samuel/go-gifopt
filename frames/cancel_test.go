package frames_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"samuelks.com/gifopt/frames"
	"samuelks.com/gifopt/gifdiff"
	"samuelks.com/gifopt/internal/giftest"
)

// Wherever Optimize is stopped, the GIF has to render the same.
func TestOptimizeCanceled(t *testing.T) {
	for _, f := range giftest.Fixtures() {
		t.Run(f.Name, func(t *testing.T) {
			for n := 0; ; n++ {
				g := f.GIF()
				err := frames.Optimize(giftest.CancelAfter(n), g, frames.Config{})
				if err != nil && !errors.Is(err, context.Canceled) {
					t.Fatalf("stopped at check %d: got %v, want context.Canceled", n, err)
				}
				if res := gifdiff.Compare(f.GIF(), g); res.HasVisualDiff() {
					t.Fatalf("stopped at check %d: renders differently:\n  %s",
						n, strings.Join(res.VisualMessages(), "\n  "))
				}
				if err != nil {
					continue
				}
				return
			}
		})
	}
}

// The context has to be checked for every frame while the palettes are cleaned up, while
// the frames are rebuilt, and twice while the color tables are chosen.
func TestOptimizeChecksContextPerFrame(t *testing.T) {
	g := giftest.ByName("full-frames-opaque")
	checks := 4*len(g.Image) - 1
	if err := frames.Optimize(giftest.CancelAfter(checks), g, frames.Config{}); !errors.Is(err, context.Canceled) {
		t.Errorf("not canceled after %d checks for %d frames: got %v", checks, len(g.Image), err)
	}
}
