package frames

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"slices"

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
	var images []*image.Paletted
	var delays []int
	var disposal []byte
	// shown is the canvas while the last of images is.
	shown := gifcanvas.NewRect(bounds)
	drawn := gifcanvas.NewRect(bounds)
	add := func(im *image.Paletted, delay int) {
		images = append(images, im)
		delays = append(delays, delay)
		disposal = append(disposal, gif.DisposalNone)
	}
	for i, canvas := range gifcanvas.Frames(g, bounds) {
		if err := ctx.Err(); err != nil {
			return err
		}
		last := len(images) - 1
		if drop[i] {
			delay := gifcanvas.BrowserDelay(delays[last]) + gifcanvas.BrowserDelay(g.Delay[i])
			if delay <= maxDelay {
				delays[last] = delay
			} else {
				add(onePixelFrame(bounds.Min.X, bounds.Min.Y, color.Palette{color.RGBA{}}, 0), g.Delay[i])
			}
			continue
		}

		d := diffCanvas(canvas, shown, 0)
		if !d.erase.Empty() {
			// Only clearing the frame before can make pixels transparent.
			images[last] = growFrame(images[last], d.erase, shown)
			disposal[last] = gif.DisposalBackground
			shown.ClearRect(images[last].Rect)
			d = diffCanvas(canvas, shown, 0)
		}
		// Use the frame as it is if that works. Its transparent pixels may have been chosen
		// to compress well.
		im := g.Image[i]
		drawn.CopyFrom(shown)
		drawn.Composite(im)
		if im.Rect.Empty() || !drawn.Equal(canvas) {
			if im, err = paintDiff(ctx, canvas, shown, d.diff); err != nil {
				return err
			}
		}
		add(im, g.Delay[i])
		shown.CopyFrom(canvas)
	}

	g.Config.Width, g.Config.Height = gifcanvas.Size(g)
	g.Image, g.Delay, g.Disposal = images, delays, disposal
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

// growFrame returns im with its rectangle grown to cover need, without changing what it
// shows, which is canvas. If im uses 256 colors, it may lose the least used one.
func growFrame(im *image.Paletted, need image.Rectangle, canvas *gifcanvas.Canvas) *image.Paletted {
	transparent := findTransparentColor(im.Palette)
	if transparent < 0 && !need.In(im.Rect) {
		im = clonePalettedImage(im)
		transparent = len(im.Palette)
		if transparent == maxColors {
			used := paletteUseCounts(im)
			transparent = replaceLeastUsedColor(im, used[:])
		}
		im.Palette = paletteWithTransparentEntry(slices.Clone(im.Palette), transparent, color.RGBA{})
	}
	grown, _ := expandFrame(im, need, canvas, &paletteIndex{transparent: transparent})
	return grown
}

// paintDiff returns a frame covering r that changes shown to target, which must not need any
// pixel to become transparent. Pixels that don't change are left transparent. If r is
// empty, the frame is a single such pixel.
//
// If the changed pixels have too many colors, they get similar ones.
func paintDiff(ctx context.Context, target, shown *gifcanvas.Canvas, r image.Rectangle) (*image.Paletted, error) {
	palette := color.Palette{color.RGBA{}}
	if r.Empty() {
		return onePixelFrame(target.Rect.Min.X, target.Rect.Min.Y, palette, 0), nil
	}

	changed := func(fn func(x, y int, c color.RGBA)) {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				if c := target.RGBAAt(x, y); c != shown.RGBAAt(x, y) {
					fn(x, y, c)
				}
			}
		}
	}

	counts := make(map[color.RGBA]int64)
	var order []color.RGBA
	changed(func(_, _ int, c color.RGBA) {
		if counts[c] == 0 {
			order = append(order, c)
		}
		counts[c]++
	})
	drawn := func(c color.RGBA) color.RGBA { return c }
	if limit := maxColors - 1; len(order) > limit {
		rgb := make(map[uint32]int64, len(counts))
		for c, count := range counts {
			rgb[uint32(c.R)<<16|uint32(c.G)<<8|uint32(c.B)] += count
		}
		chosen, err := chooseColors(ctx, weighColors(rgb), limit)
		if err != nil {
			return nil, err
		}
		replacements := make(replacementColors)
		drawn = func(c color.RGBA) color.RGBA { return replacements.get(c, chosen) }
	}

	indices := make(map[color.RGBA]byte, len(order))
	added := make(map[color.RGBA]byte)
	for _, c := range order {
		d := drawn(c)
		if _, ok := added[d]; !ok {
			added[d] = byte(len(palette))
			palette = append(palette, d)
		}
		indices[c] = added[d]
	}
	im := image.NewPaletted(r, palette)
	changed(func(x, y int, c color.RGBA) { im.Pix[im.PixOffset(x, y)] = indices[c] })
	return im, nil
}
