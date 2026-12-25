package frames

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"iter"
	"slices"

	"samuelks.com/gifopt/internal/gifcanvas"
)

// Crop cuts g to the part of the screen in r, which becomes the whole screen. What is left looks
// the same, and the number of frames and their timing don't change. If r reaches past the edges of
// the screen, only the part inside counts, and it is an error if there is none.
//
// Optimize does this first when Config.LossyCrop is set.
func Crop(g *gif.GIF, r image.Rectangle) error {
	if err := validate(g); err != nil {
		return err
	}
	w, h := gifcanvas.Size(g)
	screen := image.Rect(0, 0, w, h)
	area := r.Intersect(screen)
	if area.Empty() {
		return fmt.Errorf("frames: cannot crop to %v, which has no part of the %dx%d screen", r, w, h)
	}
	if area == screen {
		return nil
	}
	for i, im := range g.Image {
		visible := im.Rect.Intersect(area)
		if visible.Empty() {
			g.Image[i] = hiddenFrame(im.Palette)
			if i < len(g.Disposal) {
				// Its one pixel must not clear anything.
				g.Disposal[i] = gif.DisposalNone
			}
			continue
		}
		g.Image[i] = &image.Paletted{
			Pix:     im.Pix[im.PixOffset(visible.Min.X, visible.Min.Y):],
			Stride:  im.Stride,
			Rect:    visible.Sub(area.Min),
			Palette: im.Palette,
		}
	}
	g.Config.Width, g.Config.Height = area.Dx(), area.Dy()
	return nil
}

// hiddenFrame returns a frame that shows nothing. It has the colors of pal, except for one if that
// is full, since Optimize may need them.
func hiddenFrame(pal color.Palette) *image.Paletted {
	transparent := findTransparentColor(pal)
	if transparent < 0 {
		transparent = min(len(pal), maxColors-1)
		pal = paletteWithTransparentEntry(slices.Clone(pal), transparent, color.RGBA{})
	}
	return onePixelFrame(0, 0, pal, byte(transparent))
}

// Downscale makes g smaller, with the same proportions, so that it is at most maxWidth wide and
// maxHeight high. 0 means no limit. A GIF that already fits is left as it is.
//
// Each pixel becomes the average of the area it covers, or transparent if more than half of that is.
// What doesn't change from one frame to the next still doesn't.
//
// Averages are new colors, and all frames together get at most 255 of them. A GIF with fewer colors
// than that gets no more than it had, or 64, since more would make it hard to compress. Use
// ReduceColors to get fewer.
//
// The number of frames and their timing don't change, but every frame is drawn anew, so g is not
// always smaller before it is optimized. Optimize does this when Config.LossyMaxWidth or
// Config.LossyMaxHeight is set.
//
// If ctx is done first, it returns ctx.Err() and leaves g alone, as with any error.
func Downscale(ctx context.Context, g *gif.GIF, maxWidth, maxHeight int) error {
	if err := validate(g); err != nil {
		return err
	}
	if maxWidth < 0 || maxHeight < 0 {
		return errMaxSize(maxWidth, maxHeight)
	}
	var oldSize image.Point
	oldSize.X, oldSize.Y = gifcanvas.Size(g)
	newSize := fitSize(oldSize, maxWidth, maxHeight)
	if newSize == oldSize {
		return nil
	}

	s := newScaler(visibleBounds(g), oldSize, newSize)
	chosen, err := chooseScaledColors(ctx, g, s)
	if err != nil {
		return err
	}
	replacements := make(replacementColors)
	out := newRebuilder(s.to)
	for i, canvas := range s.frames(g) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if chosen != nil {
			replacements.apply(canvas, chosen)
		}
		if err := out.add(ctx, canvas, nil, g.Delay[i]); err != nil {
			return err
		}
	}
	if len(out.images) == 1 && !usesTransparency(out.images) {
		removeFirstColor(out.images[0])
	}
	out.replaceFrames(g)
	g.Config.Width, g.Config.Height = newSize.X, newSize.Y
	return nil
}

func errMaxSize(width, height int) error {
	return fmt.Errorf("frames: cannot scale to at most %dx%d, want 0 or more", width, height)
}

// removeFirstColor removes the first color of im's palette, which no pixel may use.
func removeFirstColor(im *image.Paletted) {
	im.Palette = im.Palette[1:]
	for i := range im.Pix {
		im.Pix[i]--
	}
}

// minScaledColors is how many colors Downscale can always use, so that edges in a GIF with very few
// colors come out smooth.
const minScaledColors = 64

// chooseScaledColors returns the colors to draw g in after scaling it, or nil if it can keep those
// that s gives.
func chooseScaledColors(ctx context.Context, g *gif.GIF, s *scaler) ([][3]int32, error) {
	before, err := shownColors(ctx, gifcanvas.Frames(g, s.from))
	if err != nil {
		return nil, err
	}
	after, err := shownColors(ctx, s.frames(g))
	if err != nil {
		return nil, err
	}
	// One entry of every palette is for transparency.
	limit := min(max(len(before), minScaledColors), maxColors-1)
	if len(after) <= limit {
		return nil, nil
	}
	colors := weighColors(groupColors(after))
	if len(colors) <= limit {
		chosen := make([][3]int32, len(colors))
		for i, c := range colors {
			chosen[i] = c.rgb
		}
		return chosen, nil
	}
	return chooseColors(ctx, colors, limit)
}

// groupColors replaces colors that have the top 5 bits of each channel in common with their average.
// Averaging makes a great many colors, each shown by a few pixels. That is slow to choose from, and
// weighColors would give a smooth area more weight than a flat one.
func groupColors(counts map[uint32]int64) map[uint32]int64 {
	type group struct{ r, g, b, count int64 }
	groups := make(map[uint32]group)
	for c, count := range counts {
		key := c & 0xF8F8F8
		s := groups[key]
		s.r += int64(c>>16) * count
		s.g += int64(c>>8&255) * count
		s.b += int64(c&255) * count
		s.count += count
		groups[key] = s
	}
	averages := make(map[uint32]int64, len(groups))
	for _, s := range groups {
		mean := func(sum int64) uint32 { return uint32((sum + s.count/2) / s.count) }
		// Averages stay within their group, so no two are equal.
		averages[mean(s.r)<<16|mean(s.g)<<8|mean(s.b)] = s.count
	}
	return averages
}

// fitSize returns size scaled down to at most the given width and height, of which 0 means no
// limit, with the same proportions.
func fitSize(size image.Point, maxWidth, maxHeight int) image.Point {
	if (maxWidth == 0 || maxWidth >= size.X) && (maxHeight == 0 || maxHeight >= size.Y) {
		return size
	}
	w, h := max(int64(size.X), 1), max(int64(size.Y), 1)
	limitW, limitH := w, h
	if maxWidth != 0 {
		limitW = min(w, int64(maxWidth))
	}
	if maxHeight != 0 {
		limitH = min(h, int64(maxHeight))
	}
	if limitW*h <= limitH*w {
		return image.Pt(int(limitW), int(max((h*limitW+w/2)/w, 1)))
	}
	return image.Pt(int(max((w*limitH+h/2)/h, 1)), int(limitH))
}

// scaler scales canvases down. Each pixel of the result is the average of the area it covers.
type scaler struct {
	// from is the part of the screen that is scaled, and to where it ends up.
	from, to image.Rectangle
	// oldSize and newSize are the size of the screen before and after.
	oldSize, newSize image.Point

	out *gifcanvas.Canvas
	// sums has the weighted sums of red, green and blue and the weight of the opaque pixels,
	// for each pixel of the row of to being made. row has them for one source row only. Both
	// have an entry more than that, for a weight of 0 past the end.
	row, sums [][4]int64
}

// newScaler returns a scaler for canvases that cover from.
func newScaler(from image.Rectangle, oldSize, newSize image.Point) *scaler {
	down := func(v, n, d int) int { return int(int64(v) * int64(n) / int64(d)) }
	up := func(v, n, d int) int { return int((int64(v)*int64(n) + int64(d) - 1) / int64(d)) }
	to := image.Rect(
		down(from.Min.X, newSize.X, oldSize.X), down(from.Min.Y, newSize.Y, oldSize.Y),
		up(from.Max.X, newSize.X, oldSize.X), up(from.Max.Y, newSize.Y, oldSize.Y),
	)
	return &scaler{
		from:    from,
		to:      to,
		oldSize: oldSize,
		newSize: newSize,
		out:     gifcanvas.NewRect(to),
		row:     make([][4]int64, to.Dx()+1),
		sums:    make([][4]int64, to.Dx()+1),
	}
}

// frames is gifcanvas.Frames with every canvas scaled.
func (s *scaler) frames(g *gif.GIF) iter.Seq2[int, *gifcanvas.Canvas] {
	return func(yield func(int, *gifcanvas.Canvas) bool) {
		for i, canvas := range gifcanvas.Frames(g, s.from) {
			if !yield(i, s.scale(canvas)) {
				return
			}
		}
	}
}

// share returns the first pixel of the result that source pixel i is part of, and its weights in
// that and the next one. The weights in each pixel of the result add up to oldLen.
func share(i, oldLen, newLen int) (first int, w0, w1 int64) {
	start := int64(i) * int64(newLen)
	first = int(start / int64(oldLen))
	w0 = min(int64(first+1)*int64(oldLen)-start, int64(newLen))
	return first, w0, int64(newLen) - w0
}

// scale returns c scaled down, in a canvas that the next call overwrites.
func (s *scaler) scale(c *gifcanvas.Canvas) *gifcanvas.Canvas {
	clear(s.sums)
	y := s.to.Min.Y
	for sy := s.from.Min.Y; sy < s.from.Max.Y; sy++ {
		clear(s.row)
		pix := c.Pix[c.PixOffset(s.from.Min.X, sy):]
		for sx := s.from.Min.X; sx < s.from.Max.X; sx, pix = sx+1, pix[4:] {
			if pix[3] == 0 {
				continue
			}
			x, w0, w1 := share(sx, s.oldSize.X, s.newSize.X)
			at := s.row[x-s.to.Min.X:][:2]
			for i := range 3 {
				v := int64(pix[i])
				at[0][i] += v * w0
				at[1][i] += v * w1
			}
			at[0][3] += w0
			at[1][3] += w1
		}
		dy, w0, w1 := share(sy, s.oldSize.Y, s.newSize.Y)
		if dy != y {
			s.write(y)
			y = dy
		}
		s.addRow(w0)
		if w1 > 0 {
			s.write(y)
			y++
			s.addRow(w1)
		}
	}
	if y < s.to.Max.Y {
		s.write(y)
	}
	return s.out
}

// addRow adds row to sums with the given weight.
func (s *scaler) addRow(w int64) {
	for i := range s.sums {
		for k := range 4 {
			s.sums[i][k] += s.row[i][k] * w
		}
	}
}

// write stores the averages of sums as row y of the result, and starts new sums.
func (s *scaler) write(y int) {
	total := int64(s.oldSize.X) * int64(s.oldSize.Y)
	pix := s.out.Pix[s.out.PixOffset(s.to.Min.X, y):]
	for i := range s.to.Dx() {
		v := s.sums[i]
		var c [4]byte
		if a := v[3]; a*2 >= total {
			c = [4]byte{byte((v[0] + a/2) / a), byte((v[1] + a/2) / a), byte((v[2] + a/2) / a), 255}
		}
		copy(pix[i*4:], c[:])
	}
	clear(s.sums)
}
