package frames

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"iter"
	"math"
	"slices"

	"samuelks.com/gifopt/internal/gifcanvas"
	"samuelks.com/gifopt/internal/gifpix"
)

// minReducedColors is the smallest limit ReduceColors accepts: one color and transparency.
const minReducedColors = 2

// ReduceColors changes g to show at most n colors, from 2 to 256, which is lossy. Transparency
// counts as one of them. It is always counted for an animation, since Optimize needs it, so
// the color tables of the result have at most n entries once optimized.
//
// All frames get the same colors, chosen by how many pixels show each one over the whole
// animation, though a color shown by few still counts for something. A color becomes the closest
// of them wherever it appears, without dithering (see DitherColors), so what doesn't change from
// one frame to the next still doesn't. Frames whose differences disappear are left for Optimize
// to merge.
//
// Only palettes are replaced; pixels, timing and transparency stay as they are. Reducing the
// colors of a GIF again with the same n does nothing.
//
// Optimize does this first when Config.LossyMaxColors is set.
//
// If ctx is done first, it returns ctx.Err() and leaves g alone, as with any error.
func ReduceColors(ctx context.Context, g *gif.GIF, n int) error {
	chosen, err := chooseShownColors(ctx, g, n)
	if err != nil || chosen == nil {
		return err
	}

	replacements := make(replacementColors)
	reduce := func(pal color.Palette) color.Palette {
		pal = slices.Clone(pal)
		for i, c := range pal {
			if c == nil || isColorTransparent(c) {
				pal[i] = color.RGBA{}
				continue
			}
			key := color.RGBAModel.Convert(c).(color.RGBA) //nolint:forcetypeassert // RGBAModel always returns RGBA.
			pal[i] = replacements.get(key, chosen)
		}
		return pal
	}
	for _, im := range g.Image {
		im.Palette = reduce(im.Palette)
	}
	if pal, ok := g.Config.ColorModel.(color.Palette); ok {
		g.Config.ColorModel = reduce(pal)
	}
	return nil
}

// chooseShownColors returns the colors to use for g to show at most n, not counting transparency.
// It returns nil if g already shows no more than that.
func chooseShownColors(ctx context.Context, g *gif.GIF, n int) ([][3]int32, error) {
	if err := validate(g); err != nil {
		return nil, err
	}
	if n < minReducedColors || n > maxColors {
		return nil, errColorLimit(n)
	}

	counts, err := shownColors(ctx, gifcanvas.Frames(g, visibleBounds(g)))
	if err != nil {
		return nil, err
	}
	if reservesTransparency(g) {
		n--
	}
	if len(counts) <= n {
		return nil, nil
	}
	return chooseColors(ctx, weighColors(counts), n)
}

// reservesTransparency reports whether transparency counts as one of the colors of g.
func reservesTransparency(g *gif.GIF) bool {
	return len(g.Image) > 1 || usesTransparency(g.Image)
}

func opaque(c [3]int32) color.RGBA {
	return color.RGBA{R: uint8(c[0]), G: uint8(c[1]), B: uint8(c[2]), A: 255}
}

// replacementColors remembers which color replaces another.
type replacementColors map[color.RGBA]color.RGBA

// get returns the one of chosen that replaces c.
func (r replacementColors) get(c color.RGBA, chosen [][3]int32) color.RGBA {
	replacement, ok := r[c]
	if !ok {
		k := nearestColor(chosen, [3]int32{int32(c.R), int32(c.G), int32(c.B)})
		replacement = opaque(chosen[k])
		r[c] = replacement
	}
	return replacement
}

// apply replaces the colors of c.
func (r replacementColors) apply(c *gifcanvas.Canvas, chosen [][3]int32) {
	var last, replacement color.RGBA
	for pix := c.Pix; len(pix) >= 4; pix = pix[4:] {
		if pix[3] == 0 {
			continue
		}
		if v := (color.RGBA{R: pix[0], G: pix[1], B: pix[2], A: pix[3]}); v != last {
			last, replacement = v, r.get(v, chosen)
		}
		pix[0], pix[1], pix[2], pix[3] = replacement.R, replacement.G, replacement.B, replacement.A
	}
}

func errColorLimit(n int) error {
	return fmt.Errorf("frames: cannot reduce to %d colors, want %d to %d", n, minReducedColors, maxColors)
}

// usesTransparency reports whether any pixel is transparent.
func usesTransparency(ims []*image.Paletted) bool {
	for _, im := range ims {
		for i, count := range paletteUseCounts(im) {
			if count > 0 && isColorTransparent(im.Palette[i]) {
				return true
			}
		}
	}
	return false
}

// visibleBounds returns the part of the screen the frames of g cover.
func visibleBounds(g *gif.GIF) image.Rectangle {
	return gifcanvas.Bounds(g).Intersect(image.Rect(0, 0, math.MaxInt, math.MaxInt))
}

// weightedColor is a color and how much it matters.
type weightedColor struct {
	rgb    [3]int32
	weight int64
}

// shownColors returns how many pixels show each color, keyed by 0xRRGGBB, over all canvases of an
// animation. A still background counts in every frame.
func shownColors(ctx context.Context, canvases iter.Seq2[int, *gifcanvas.Canvas]) (map[uint32]int64, error) {
	const cacheBits = 12
	// Counts are gathered in a small cache, because adding every pixel to the map is slow.
	var cache [1 << cacheBits]struct {
		key   uint32
		count int64
	}
	counts := make(map[uint32]int64)
	for _, canvas := range canvases {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for pix := canvas.Pix; len(pix) >= 4; pix = pix[4:] {
			if pix[3] == 0 {
				continue
			}
			key := uint32(pix[0])<<16 | uint32(pix[1])<<8 | uint32(pix[2])
			e := &cache[key*0x9E3779B1>>(32-cacheBits)]
			if e.key != key {
				if e.count > 0 {
					counts[e.key] += e.count
				}
				e.key, e.count = key, 0
			}
			e.count++
		}
	}
	for _, e := range cache {
		if e.count > 0 {
			counts[e.key] += e.count
		}
	}

	return counts, nil
}

// weighColors returns the colors with the given counts, keyed by 0xRRGGBB, in a fixed order.
//
// The weight of a color is the square root of its count. With the count itself, large areas
// take nearly every color, and small details that stand out by their color lose it.
func weighColors(counts map[uint32]int64) []weightedColor {
	colors := make([]weightedColor, 0, len(counts))
	for key, count := range counts {
		colors = append(colors, weightedColor{
			rgb:    [3]int32{int32(key >> 16), int32(key >> 8 & 255), int32(key & 255)},
			weight: int64(math.Sqrt(float64(count))),
		})
	}
	slices.SortFunc(colors, func(a, b weightedColor) int { return slices.Compare(a.rgb[:], b.rgb[:]) })
	return colors
}

// maxRefinements limits how often chooseColors improves its choice.
const maxRefinements = 16

// chooseColors returns n colors that are close to the given ones, of which there must be more
// than n. It splits them into groups, always the one with the largest error next, and then
// refines the averages of those with k-means. It reorders colors.
func chooseColors(ctx context.Context, colors []weightedColor, n int) ([][3]int32, error) {
	groups := make([]colorGroup, 1, n)
	groups[0] = newColorGroup(colors)
	for len(groups) < n {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		worst := 0
		for i := range groups {
			if groups[i].err > groups[worst].err {
				worst = i
			}
		}
		if len(groups[worst].colors) < 2 {
			break
		}
		a, b := groups[worst].split()
		groups[worst] = a
		groups = append(groups, b)
	}
	chosen := make([][3]int32, len(groups))
	for i := range groups {
		chosen[i] = groups[i].mean()
	}

	for range maxRefinements {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sums := make([]colorSum, len(chosen))
		for _, c := range colors {
			k := nearestColor(chosen, c.rgb)
			sums[k].add(c)
		}
		changed := false
		for i := range sums {
			if sums[i].weight == 0 {
				continue
			}
			if m := sums[i].mean(); m != chosen[i] {
				chosen[i] = m
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	return chosen, nil
}

// nearestColor returns the index of the color closest to c, the first on a tie.
func nearestColor(colors [][3]int32, c [3]int32) int {
	index, distance := 0, int32(math.MaxInt32)
	for i := range colors {
		o := &colors[i]
		r, g, b := c[0]-o[0], c[1]-o[1], c[2]-o[2]
		if d := r*r + g*g + b*b; d < distance {
			index, distance = i, d
		}
	}
	return index
}

// colorSum adds up colors, by their weights.
type colorSum struct {
	sum    [3]int64
	weight int64
}

func (s *colorSum) add(c weightedColor) {
	for i, v := range c.rgb {
		s.sum[i] += int64(v) * c.weight
	}
	s.weight += c.weight
}

func (s *colorSum) mean() [3]int32 {
	var m [3]int32
	for i, v := range s.sum {
		m[i] = int32((v + s.weight/2) / s.weight)
	}
	return m
}

// squared returns the squared length of the sum over the weight.
func (s *colorSum) squared() float64 {
	r, g, b := float64(s.sum[0]), float64(s.sum[1]), float64(s.sum[2])
	return (r*r + g*g + b*b) / float64(s.weight)
}

// colorGroup is a set of colors to be replaced by one.
type colorGroup struct {
	colorSum

	colors []weightedColor
	// err is the sum of the squared distances to the mean, and axis the channel that adds
	// most to it.
	err  float64
	axis int
}

func newColorGroup(colors []weightedColor) colorGroup {
	g := colorGroup{colors: colors}
	for _, c := range colors {
		g.add(c)
	}
	var errs [3]float64
	for _, c := range colors {
		for i, v := range c.rgb {
			d := float64(v) - float64(g.sum[i])/float64(g.weight)
			errs[i] += d * d * float64(c.weight)
		}
	}
	for i, e := range errs {
		g.err += e
		if e > errs[g.axis] {
			g.axis = i
		}
	}
	return g
}

// split divides g, which must have at least two colors, along its axis, where that leaves the
// smallest error.
func (g *colorGroup) split() (a, b colorGroup) {
	axis := g.axis
	slices.SortFunc(g.colors, func(a, b weightedColor) int {
		return cmp.Or(cmp.Compare(a.rgb[axis], b.rgb[axis]), slices.Compare(a.rgb[:], b.rgb[:]))
	})
	// The error is smallest where the squared sums over the weights add up to the most.
	at, best := 1, 0.0
	var low colorSum
	for i, c := range g.colors[:len(g.colors)-1] {
		low.add(c)
		high := colorSum{weight: g.weight - low.weight}
		for k := range high.sum {
			high.sum[k] = g.sum[k] - low.sum[k]
		}
		if v := low.squared() + high.squared(); v > best {
			at, best = i+1, v
		}
	}
	return newColorGroup(g.colors[:at]), newColorGroup(g.colors[at:])
}

// validate returns an error if g is not a GIF this package can work on.
func validate(g *gif.GIF) error {
	if g == nil || len(g.Image) == 0 {
		return errors.New("frames: no images")
	}
	if len(g.Delay) != len(g.Image) {
		return fmt.Errorf("frames: delay count %d does not match image count %d", len(g.Delay), len(g.Image))
	}
	for i, im := range g.Image {
		if err := gifpix.Validate(im); err != nil {
			return fmt.Errorf("frames: image %d: %w", i, err)
		}
	}
	return nil
}
