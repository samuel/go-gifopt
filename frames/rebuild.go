package frames

import (
	"context"
	"image"
	"image/color"
	"image/gif"
	"slices"

	"samuelks.com/gifopt/internal/gifcanvas"
)

// rebuilder makes the frames of an animation from what each of them has to show. The result
// is valid, not small; that is up to Optimize.
type rebuilder struct {
	images   []*image.Paletted
	delays   []int
	disposal []byte
	// shown is the canvas while the last of images is. drawn is for trying a frame.
	shown, drawn *gifcanvas.Canvas
}

// newRebuilder returns a rebuilder for canvases that cover bounds.
func newRebuilder(bounds image.Rectangle) *rebuilder {
	return &rebuilder{shown: gifcanvas.NewRect(bounds), drawn: gifcanvas.NewRect(bounds)}
}

// add appends a frame that shows canvas. It is im if drawing that gives the right result, as its
// transparent pixels may have been chosen to compress well. im can be nil.
func (b *rebuilder) add(ctx context.Context, canvas *gifcanvas.Canvas, im *image.Paletted, delay int) error {
	d := diffCanvas(canvas, b.shown, 0)
	if !d.erase.Empty() {
		// Only clearing the frame before can make pixels transparent.
		last := len(b.images) - 1
		b.images[last] = growFrame(b.images[last], d.erase, b.shown)
		b.disposal[last] = gif.DisposalBackground
		b.shown.ClearRect(b.images[last].Rect)
		d = diffCanvas(canvas, b.shown, 0)
	}
	if im == nil || im.Rect.Empty() || !b.draws(im, canvas) {
		var err error
		if im, err = paintDiff(ctx, canvas, b.shown, d.diff); err != nil {
			return err
		}
	}
	b.append(im, delay)
	b.shown.CopyFrom(canvas)
	return nil
}

// draws reports whether drawing im over what is shown gives canvas.
func (b *rebuilder) draws(im *image.Paletted, canvas *gifcanvas.Canvas) bool {
	b.drawn.CopyFrom(b.shown)
	b.drawn.Composite(im)
	return b.drawn.Equal(canvas)
}

// extend shows the last frame for longer, by a frame's delay as browsers play it.
func (b *rebuilder) extend(delay int) {
	last := len(b.images) - 1
	if sum := gifcanvas.BrowserDelay(b.delays[last]) + gifcanvas.BrowserDelay(delay); sum <= maxDelay {
		b.delays[last] = sum
		return
	}
	origin := b.shown.Rect.Min
	b.append(onePixelFrame(origin.X, origin.Y, color.Palette{color.RGBA{}}, 0), delay)
}

func (b *rebuilder) append(im *image.Paletted, delay int) {
	b.images = append(b.images, im)
	b.delays = append(b.delays, delay)
	b.disposal = append(b.disposal, gif.DisposalNone)
}

// replaceFrames gives g the frames that were added.
func (b *rebuilder) replaceFrames(g *gif.GIF) {
	g.Image, g.Delay, g.Disposal = b.images, b.delays, b.disposal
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
