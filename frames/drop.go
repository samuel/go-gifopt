package frames

import (
	"context"
	"fmt"
	"image/gif"

	"samuelks.com/gifopt/internal/gifcanvas"
)

// minDropInterval is the smallest interval DropFrames accepts.
const minDropInterval = 2

// DropFrames removes one of every n frames of g, for n of 2 or more, which is lossy. The frame
// before a dropped one is shown for longer instead, so every other frame still appears at the
// same time and the animation takes as long.
//
// Of every n frames, the one shown for the shortest time is dropped, or the last of those. That
// is every nth frame when all are shown equally long, but keeps one the animation pauses on.
// The first frame always stays. Frames that look the same as the one before count as part of
// it. A last group of fewer than n stays whole.
//
// A frame may have to draw what a dropped one before it would have. If that takes more colors
// than a frame can have, they are replaced by similar ones, as ReduceColors does.
//
// Frames that don't depend on a dropped one keep their pixels and palettes. Others may get a
// palette of their own, and only DisposalNone and DisposalBackground are used, so g is not
// always smaller before it is optimized. Optimize does this first when Config.LossyDropFrames
// is set.
//
// If ctx is done first, it returns ctx.Err() and leaves g alone, as with any error.
func DropFrames(ctx context.Context, g *gif.GIF, n int) error {
	if err := validate(g); err != nil {
		return err
	}
	if n < minDropInterval {
		return errDropInterval(n)
	}
	drop, err := chooseDropped(ctx, g, n)
	if err != nil || drop == nil {
		return err
	}

	bounds := visibleBounds(g)
	out := newRebuilder(bounds)
	for i, canvas := range gifcanvas.Frames(g, bounds) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if drop[i] {
			out.extend(g.Delay[i])
			continue
		}
		if err := out.add(ctx, canvas, g.Image[i], g.Delay[i]); err != nil {
			return err
		}
	}

	g.Config.Width, g.Config.Height = gifcanvas.Size(g)
	out.replaceFrames(g)
	return nil
}

func errDropInterval(n int) error {
	return fmt.Errorf("frames: cannot drop one of every %d frames, want %d or more", n, minDropInterval)
}

// chooseDropped returns which frames DropFrames drops, or nil if none.
func chooseDropped(ctx context.Context, g *gif.GIF, n int) ([]bool, error) {
	// A step is one or more frames that look the same.
	type step struct{ first, end, delay int }
	var steps []step
	bounds := visibleBounds(g)
	shown := gifcanvas.NewRect(bounds)
	for i, canvas := range gifcanvas.Frames(g, bounds) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if i == 0 || !canvas.Equal(shown) {
			steps = append(steps, step{first: i})
			shown.CopyFrom(canvas)
		}
		s := &steps[len(steps)-1]
		s.end = i + 1
		s.delay += gifcanvas.BrowserDelay(g.Delay[i])
	}
	if len(steps) < n {
		return nil, nil
	}

	drop := make([]bool, len(g.Image))
	for start := 0; start+n <= len(steps); start += n {
		group := steps[start : start+n]
		if start == 0 {
			group = group[1:]
		}
		shortest := group[0]
		for _, s := range group[1:] {
			if s.delay <= shortest.delay {
				shortest = s
			}
		}
		for i := shortest.first; i < shortest.end; i++ {
			drop[i] = true
		}
	}
	return drop, nil
}
