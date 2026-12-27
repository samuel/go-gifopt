// Package frames rebuilds the frames of an animated GIF so each stores only what
// changed, producing a smaller file that renders identically to the input.
package frames

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"math"

	"samuelks.com/gifopt/internal/gifcanvas"
	"samuelks.com/gifopt/internal/giflimit"
)

// Config controls Optimize. The zero value is lossless.
type Config struct {
	// DisableFrameCompressibilityCheck skips compressing each candidate frame to
	// pick the smallest. Faster, but gives up savings.
	DisableFrameCompressibilityCheck bool
	// DisableTransparencyBetweenFrames stops pixels unchanged from the previous
	// frame being made transparent.
	DisableTransparencyBetweenFrames bool
	// DisableDisposalSelection stops trying every disposal method per frame and
	// keeping whichever compresses smaller. A disposal the animation requires,
	// because the input clears part of the canvas, is still used.
	DisableDisposalSelection bool
	// LossyForceTransparentColor permits changing pixel colors to free a palette
	// slot for transparency when all 256 entries are in use: the least used color
	// is dropped and its pixels remapped to the nearest remaining one. Off by
	// default.
	LossyForceTransparentColor bool
	// LossyTransparencyTolerance permits leaving a pixel unpainted when the canvas
	// already shows a color within this many steps per channel of the wanted one,
	// so a displayed pixel can be off by that much. Off (0) by default. Timing is
	// unaffected, and the error does not accumulate because each comparison is
	// against what the output renders.
	//
	// It helps animations made from video and does nothing for flat, cartoon-like
	// ones, whose palettes are too coarse for a small tolerance to matter. Over the
	// corpus, 4 saves about 1% and is hard to see; 8 saves about 16% and is visible
	// side by side. A tolerance slows optimization, because every candidate is built
	// both exactly and tolerantly.
	LossyTransparencyTolerance int
	// LossyColorTolerance permits drawing a pixel in another palette color within this
	// many steps per channel of the wanted one, where that makes the pixels repeat and
	// so compress better. It implies a LossyTransparencyTolerance of at least the same
	// value, or every pixel drawn in a wrong color would have to be drawn again in the
	// next frame. A displayed pixel can be off by the larger of the two. Off (0) by
	// default.
	//
	// It helps most where LossyTransparencyTolerance finds little to do, as in a GIF
	// with few frames or a new palette in each. It adds little to one that is mostly
	// still, and nothing if the palette has no two colors this close.
	LossyColorTolerance int
	// LossyMaxColors, from 2 to 256, permits replacing colors with similar ones so that the
	// whole animation has no more than this many, counting transparency as one; see
	// ReduceColors. The other settings then apply to the result, so a tolerance comes on top
	// of the change this makes. Off (0) by default.
	LossyMaxColors int
	// LossyDither permits mixing colors in a fine pattern where LossyMaxColors leaves none that
	// is close, which hides bands in smooth areas; see DitherColors. It does nothing on its
	// own. Off by default.
	LossyDither bool
	// LossyDropFrames, 2 or more, permits dropping one of every this many frames; see
	// DropFrames. Off (0) by default.
	LossyDropFrames int
	// LossyCrop, if not zero, cuts the animation to this part of the screen; see Crop.
	LossyCrop image.Rectangle
	// LossyMaxWidth and LossyMaxHeight, if not 0, permit scaling the animation down to at most
	// this size, with the same proportions; see Downscale. That comes after LossyCrop and
	// before LossyMaxColors, which limits the new colors that scaling makes. Off (0) by default.
	LossyMaxWidth, LossyMaxHeight int
	// MaxPixels makes Optimize return ErrTooManyPixels for a GIF with more pixels than
	// this, counted over all its frames or, when larger, as the area they span. 0 means
	// no limit. Optimize needs up to about 45 bytes per pixel of that area, 60 with a tolerance, and a
	// few per pixel of the frames.
	MaxPixels int
	// Concurrency is the number of goroutines that compare ways of drawing a frame. 0 or
	// negative defaults to runtime.NumCPU(). The output does not depend on it.
	Concurrency int
}

func (c *Config) validate() error {
	if n := c.LossyMaxColors; n != 0 && (n < minReducedColors || n > maxColors) {
		return errColorLimit(n)
	}
	if n := c.LossyDropFrames; n != 0 && n < minDropInterval {
		return errDropInterval(n)
	}
	if r := c.LossyCrop; r != (image.Rectangle{}) && r.Empty() {
		return fmt.Errorf("frames: cannot crop to %v, which is empty", r)
	}
	if c.LossyMaxWidth < 0 || c.LossyMaxHeight < 0 {
		return errMaxSize(c.LossyMaxWidth, c.LossyMaxHeight)
	}
	return nil
}

// Reference changes g to what the result of Optimize with cfg has to look like: exactly, or
// within the tolerances if there are any. It does what LossyCrop, LossyMaxWidth,
// LossyMaxHeight, LossyMaxColors with LossyDither, and LossyDropFrames ask for, in that order, and nothing if none
// is set. Optimize does the same first.
func Reference(ctx context.Context, g *gif.GIF, cfg Config) error {
	if err := cfg.validate(); err != nil {
		return err
	}
	if cfg.LossyCrop != (image.Rectangle{}) {
		if err := Crop(g, cfg.LossyCrop); err != nil {
			return err
		}
	}
	if cfg.LossyMaxWidth != 0 || cfg.LossyMaxHeight != 0 {
		if err := Downscale(ctx, g, cfg.LossyMaxWidth, cfg.LossyMaxHeight); err != nil {
			return err
		}
	}
	if cfg.LossyMaxColors != 0 {
		reduce := ReduceColors
		if cfg.LossyDither {
			reduce = DitherColors
		}
		if err := reduce(ctx, g, cfg.LossyMaxColors); err != nil {
			return err
		}
	}
	// With few colors already, no frame that takes over from a dropped one has too many.
	if cfg.LossyDropFrames != 0 {
		return DropFrames(ctx, g, cfg.LossyDropFrames)
	}
	return nil
}

// tolerance returns how many steps per channel a displayed pixel may be off by.
func (c *Config) tolerance() int {
	return max(c.LossyTransparencyTolerance, c.LossyColorTolerance)
}

// ErrTooManyPixels is returned, wrapped, for a GIF over Config.MaxPixels.
var ErrTooManyPixels = giflimit.ErrTooManyPixels

// MaxScaleMultiplier is the largest multiplier Scale accepts.
const MaxScaleMultiplier = 8

// Scale enlarges every frame of the GIF by an integer multiplier, turning each pixel
// into a multiplier x multiplier square. The logical screen is scaled too. Delays,
// disposal methods and palettes are unchanged.
//
// A multiplier of 1 or less does nothing; larger than MaxScaleMultiplier is clamped
// to it.
func Scale(g *gif.GIF, multiplier int) {
	if g == nil || multiplier <= 1 {
		return
	}
	multiplier = min(multiplier, MaxScaleMultiplier)

	maxX, maxY := g.Config.Width*multiplier, g.Config.Height*multiplier
	for i, im := range g.Image {
		r := image.Rect(
			im.Rect.Min.X*multiplier,
			im.Rect.Min.Y*multiplier,
			im.Rect.Max.X*multiplier,
			im.Rect.Max.Y*multiplier,
		)
		out := image.NewPaletted(r, im.Palette)
		width := r.Dx()
		for y := im.Rect.Min.Y; y < im.Rect.Max.Y; y++ {
			srcOff := im.PixOffset(im.Rect.Min.X, y)
			src := im.Pix[srcOff : srcOff+im.Rect.Dx()]

			// Widen one row, then copy it to the rest of its block of rows.
			dstOff := out.PixOffset(r.Min.X, y*multiplier)
			row := out.Pix[dstOff : dstOff+width]
			for x, v := range src {
				for k := range multiplier {
					row[x*multiplier+k] = v
				}
			}
			for k := 1; k < multiplier; k++ {
				off := out.PixOffset(r.Min.X, y*multiplier+k)
				copy(out.Pix[off:off+width], row)
			}
		}
		g.Image[i] = out
		maxX = max(maxX, r.Max.X)
		maxY = max(maxY, r.Max.Y)
	}
	g.Config.Width, g.Config.Height = maxX, maxY
}

// Optimize rewrites an animated GIF in place to be smaller without changing what it
// renders. Duplicate palette entries are merged, frames that render identically are
// collapsed into one with their delays summed where that plays the same, and what is left
// is rewritten as a chain of deltas: each output frame paints only the pixels that differ
// from what the frames before it left on the canvas. Then each frame uses a global color
// table where its colors fit, or one with only its own colors where that is smaller.
//
// Every candidate frame is verified against a rendering of the input before it is
// accepted. If a difference cannot be expressed, the frames are left as they are
// rather than approximated. The exceptions are the Config fields whose names
// begin with Lossy, all off by default.
//
// An invalid GIF, such as one with a nil image or a pixel outside its palette, is an
// error and is left as it was.
//
// If ctx is done before Optimize is, it returns ctx.Err(). ctx is checked between frames.
// g may have been partly rewritten by then, but still renders the same, unless
// LossyForceTransparentColor or one of the settings Reference applies is set.
//
// Candidate sizes are compared with compress/lzw, so an encoder that compresses
// worse than that may still produce a larger file. The output can use every disposal
// method, but DisposalPrevious only after the first frame, where decoders agree on it.
func Optimize(ctx context.Context, g *gif.GIF, cfg Config) error {
	if err := validate(g); err != nil {
		return err
	}
	if err := cfg.validate(); err != nil {
		return err
	}
	cfg.LossyTransparencyTolerance = min(max(cfg.LossyTransparencyTolerance, 0), 255)
	cfg.LossyColorTolerance = min(max(cfg.LossyColorTolerance, 0), 255)
	clipToScreen(g)
	if err := checkSize(g, cfg.MaxPixels); err != nil {
		return err
	}
	unshareImages(g)

	if err := Reference(ctx, g, cfg); err != nil {
		return err
	}

	// The background color has to be resolved before the palettes are rewritten.
	background := backgroundColor(g)

	// Match the transparent entry's color type to the rest of the palette so direct
	// comparisons work.
	var colorTransparent color.Color
	switch g.Image[0].Palette[0].(type) {
	case color.RGBA:
		colorTransparent = color.RGBA{A: 0}
	case color.NRGBA:
		colorTransparent = color.NRGBA{A: 0}
	default:
		colorTransparent = color.Transparent
	}

	for _, im := range g.Image {
		if err := ctx.Err(); err != nil {
			return err
		}
		dedupeImagePalette(im, colorTransparent)
	}
	matchImagePalettes(g.Image, colorTransparent)

	// Never shrink the logical screen: any margin around the frames is part of what
	// the animation shows.
	w, h := gifcanvas.Size(g)
	g.Config.Width, g.Config.Height = w, h

	// The disposal slice must match the frame count on every return path below, or
	// encoders reject the result.
	disposal := make([]byte, len(g.Image))
	for i := range disposal {
		disposal[i] = gifcanvas.Disposal(g, i)
	}
	g.Disposal = disposal

	if len(g.Image) > 1 || cfg.LossyColorTolerance > 0 {
		if err := rebuildFrames(ctx, g, cfg, colorTransparent); err != nil {
			return err
		}
	}

	// Last, because the steps above change palettes and drop frames.
	if err := setColorTables(ctx, g, cfg); err != nil {
		return err
	}
	g.BackgroundIndex = paletteIndexOf(g, background)
	return nil
}

// rebuildFrames replaces g's frames with a chain of deltas, or leaves them as they are
// if the animation cannot be expressed that way. g.Disposal must be normalized.
func rebuildFrames(ctx context.Context, g *gif.GIF, cfg Config, colorTransparent color.Color) error {
	// Must run before rendering, since LossyForceTransparentColor rewrites pixel
	// colors.
	var transparent []int
	if len(g.Image) > 1 {
		transparent = chooseTransparentColors(g, cfg, colorTransparent)
	} else {
		// A single frame has nothing to leave unpainted, so don't add an entry for it.
		transparent = []int{findTransparentColor(g.Image[0].Palette)}
	}

	images, outDelays, outDisposal, err := deltaChain(ctx, chain{
		frames:      g.Image,
		delays:      g.Delay,
		disposal:    g.Disposal,
		transparent: transparent,
		bounds:      frameBounds(g),
		cfg:         cfg,
	})
	if err != nil {
		return err
	}
	if images == nil {
		// Not expressible as deltas. Keep the palette changes and leave the frames
		// as they are.
		return nil
	}
	g.Image, g.Delay, g.Disposal = images, outDelays, outDisposal
	return nil
}

// unshareImages copies every image that uses the same pixel storage as an earlier one,
// such as one image used for several frames, so each frame's pixels can be rewritten
// on their own.
func unshareImages(g *gif.GIF) {
	seen := make(map[*byte]bool, len(g.Image))
	for i, im := range g.Image {
		pix := im.Pix[:cap(im.Pix)]
		if len(pix) == 0 {
			continue
		}
		// Slices of one array, as SubImage returns, all extend to the same last byte.
		last := &pix[len(pix)-1]
		if seen[last] {
			g.Image[i] = clonePalettedImage(im)
			continue
		}
		seen[last] = true
	}
}

// frameBounds returns the smallest rectangle containing every frame. When no frame has
// any pixels it is one pixel of the screen, so that a filler frame has somewhere to go.
func frameBounds(g *gif.GIF) image.Rectangle {
	b := gifcanvas.Bounds(g)
	if b.Empty() {
		return image.Rect(0, 0, min(g.Config.Width, 1), min(g.Config.Height, 1))
	}
	return b
}

// checkSize returns an error if g has more than limit pixels.
func checkSize(g *gif.GIF, limit int) error {
	bounds := make([]image.Rectangle, len(g.Image))
	for i, im := range g.Image {
		bounds[i] = im.Rect
	}
	if err := giflimit.Check(bounds, limit); err != nil {
		return fmt.Errorf("frames: %w", err)
	}
	return nil
}

// clipToScreen crops every frame to the part at non-negative coordinates. The canvas
// starts at the origin, so nothing above or left of it is ever shown, and no encoder
// accepts a frame that reaches there. Frames past the bottom-right edge are left
// alone, because the logical screen grows to fit them.
func clipToScreen(g *gif.GIF) {
	screen := image.Rect(0, 0, math.MaxInt, math.MaxInt)
	for i, im := range g.Image {
		if r := im.Rect.Intersect(screen); r != im.Rect {
			g.Image[i] = im.SubImage(r).(*image.Paletted) //nolint:forcetypeassert // SubImage of a Paletted is always a Paletted.
		}
	}
}

// backgroundColor returns the color g.BackgroundIndex refers to, or nil when there
// is no global palette to resolve it against.
func backgroundColor(g *gif.GIF) color.Color {
	pal, ok := g.Config.ColorModel.(color.Palette)
	if !ok || int(g.BackgroundIndex) >= len(pal) {
		return nil
	}
	return pal[g.BackgroundIndex]
}

// paletteIndexOf returns the index of c in the global palette, so g.BackgroundIndex
// keeps pointing at the same color after the palettes are rewritten. It returns 0
// when c is no longer present or there is no global palette.
func paletteIndexOf(g *gif.GIF, c color.Color) byte {
	pal, ok := g.Config.ColorModel.(color.Palette)
	if !ok || c == nil {
		return 0
	}
	for i, pc := range pal {
		if i > 255 {
			break
		}
		if pc != nil && colorEqual(pc, c) {
			return byte(i)
		}
	}
	return 0
}

// samePalette reports whether every image has the same palette.
func samePalette(ims []*image.Paletted) bool {
	for _, im := range ims[1:] {
		if !paletteEqual(ims[0].Palette, im.Palette) {
			return false
		}
	}
	return true
}

// chooseTransparentColors picks the palette index each frame uses for transparency,
// leaving -1 for a frame that cannot have one. An uncovered canvas pixel can only be
// expressed with a transparent index, so one is chosen even when
// DisableTransparencyBetweenFrames is set.
//
// Palettes are modified in place: an existing transparent entry is reused, an unused
// entry is repurposed, or an entry is appended. With LossyForceTransparentColor pixel
// colors may be rewritten too, so render the animation only after calling this.
func chooseTransparentColors(g *gif.GIF, cfg Config, colorTransparent color.Color) []int {
	transparent := make([]int, len(g.Image))
	for i := range transparent {
		transparent[i] = -1
	}

	if samePalette(g.Image) {
		// With a shared palette, every frame uses the same index.
		tc := findTransparentColor(g.Image[0].Palette)
		if tc < 0 {
			if tc = firstUnusedPaletteEntry(g.Image); tc >= 0 {
				pal := paletteWithTransparentEntry(g.Image[0].Palette, tc, colorTransparent)
				for _, im := range g.Image {
					im.Palette = pal
				}
			}
		}
		if tc >= 0 {
			for i := range transparent {
				transparent[i] = tc
			}
			return transparent
		}
	} else {
		for i, im := range g.Image {
			transparent[i] = findTransparentColor(im.Palette)
		}
	}

	// Any frame still without an index needs its own modified palette.
	for i, im := range g.Image {
		if transparent[i] >= 0 {
			continue
		}
		palLen := min(len(im.Palette), 256)
		used := paletteUseCounts(im)
		tc := -1
		for j, count := range used[:palLen] {
			if count == 0 {
				tc = j
				break
			}
		}
		if tc < 0 && palLen < 256 {
			tc = palLen
		}
		if tc < 0 && cfg.LossyForceTransparentColor && !cfg.DisableTransparencyBetweenFrames {
			tc = replaceLeastUsedColor(im, used[:palLen])
		}
		if tc < 0 {
			continue
		}
		// The palette may be shared with other frames, so copy it first.
		pal := append(color.Palette(nil), im.Palette...)
		im.Palette = paletteWithTransparentEntry(pal, tc, colorTransparent)
		transparent[i] = tc
	}
	return transparent
}

// paletteWithTransparentEntry makes palette entry tc transparent, appending it when
// tc is one past the end. Existing entries are changed in place, so copy pal first if
// it is shared and the change is for one frame only.
func paletteWithTransparentEntry(pal color.Palette, tc int, colorTransparent color.Color) color.Palette {
	if tc >= len(pal) {
		return append(pal, colorTransparent)
	}
	pal[tc] = colorTransparent
	return pal
}

// paletteUseCounts returns how many pixels of im use each palette index.
func paletteUseCounts(im *image.Paletted) [256]int {
	var used [256]int
	dx := im.Rect.Dx()
	for y := im.Rect.Min.Y; y < im.Rect.Max.Y; y++ {
		off := im.PixOffset(im.Rect.Min.X, y)
		for _, b := range im.Pix[off : off+dx] {
			used[b]++
		}
	}
	return used
}

// firstUnusedPaletteEntry returns the lowest palette index no frame uses, which may
// be one past the end of the palette, or -1 when all 256 entries are in use.
func firstUnusedPaletteEntry(ims []*image.Paletted) int {
	var used [256]int
	for _, im := range ims {
		counts := paletteUseCounts(im)
		for i, c := range counts {
			used[i] += c
		}
	}
	for i, c := range used {
		if c == 0 {
			return i
		}
	}
	return -1
}

// replaceLeastUsedColor frees a palette slot by remapping the pixels of the least
// used color to the nearest remaining color, and returns the freed index. This is
// lossy and only used with LossyForceTransparentColor.
func replaceLeastUsedColor(im *image.Paletted, used []int) int {
	leastUsed := smallestIntValueIndex(used)
	if leastUsed < 0 {
		return -1
	}
	nearest := nearestColorIndex(im.Palette, leastUsed)
	if nearest < 0 {
		return -1
	}
	for i, v := range im.Pix {
		if v == byte(leastUsed) {
			im.Pix[i] = byte(nearest)
		}
	}
	return leastUsed
}

// nearestColorIndex returns the palette entry closest to entry skip, or -1 when the
// palette holds nothing else.
func nearestColorIndex(pal color.Palette, skip int) int {
	r0, g0, b0, a0 := pal[skip].RGBA()
	nearest := -1
	closest := 4 * 256 * 256 // larger than any valid distance
	for i, c := range pal {
		if i == skip || c == nil {
			continue
		}
		r, g, b, a := c.RGBA()
		dr, dg, db, da := int(r>>8)-int(r0>>8), int(g>>8)-int(g0>>8), int(b>>8)-int(b0>>8), int(a>>8)-int(a0>>8)
		if d := dr*dr + dg*dg + db*db + da*da; d < closest {
			nearest = i
			closest = d
		}
	}
	return nearest
}
