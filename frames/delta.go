package frames

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"math"
	"runtime"
	"slices"
	"sync"

	"samuelks.com/gifopt/internal/gifcanvas"
)

// The delta model: each output frame is built from the target canvas (what a viewer
// should see, rendered by internal/gifcanvas using the input's disposal methods) and
// the canvas produced by the frames emitted so far. The input frame at that position
// supplies only its palette and candidate transparency.
//
// A frame cannot clear a pixel back to transparent (only a disposal can), and cannot
// paint a color missing from its palette, though it can leave a pixel that already
// shows that color alone. When either would be needed, that option is
// unavailable.

// paletteIndex maps composited canvas colors back to palette indices, the inverse of
// gifcanvas.Composite.
type paletteIndex struct {
	palette color.Palette
	// colors is a hash table with at least four slots per palette entry, probed
	// linearly. A slot is empty if its color has no alpha.
	colors [1 << paletteIndexBits]struct {
		color color.RGBA
		index byte
	}
	// transparent is the palette entry to use for a pixel that must leave the
	// canvas untouched, or -1 when the palette has no transparent entry.
	transparent int
}

const paletteIndexBits = 10

// slot returns the slot holding c, or the empty one where it belongs. c must have alpha.
func (p *paletteIndex) slot(c color.RGBA) int {
	key := uint32(c.R) | uint32(c.G)<<8 | uint32(c.B)<<16 | uint32(c.A)<<24
	i := key * 0x9E3779B1 >> (32 - paletteIndexBits)
	for p.colors[i].color.A != 0 && p.colors[i].color != c {
		i = (i + 1) % uint32(len(p.colors))
	}
	return int(i)
}

// newPaletteIndex builds the reverse lookup for pal. transparent is this frame's
// transparent slot, or -1 if it has none.
func newPaletteIndex(pal color.Palette, transparent int) *paletteIndex {
	p := &paletteIndex{
		palette:     pal,
		transparent: transparent,
	}
	for i, c := range pal {
		if i > 255 {
			break
		}
		if c == nil {
			continue
		}
		cr, cg, cb, ca := c.RGBA()
		key := color.RGBA{R: uint8(cr >> 8), G: uint8(cg >> 8), B: uint8(cb >> 8), A: uint8(ca >> 8)}
		if key.A == 0 {
			continue
		}
		// Keep the lowest index for a color: a smaller maximum pixel index lets
		// the encoder choose a smaller LZW literal width.
		if s := &p.colors[p.slot(key)]; s.color.A == 0 {
			s.color, s.index = key, byte(i)
		}
	}
	return p
}

// index returns the palette entry that renders as c. A fully transparent color maps
// to the frame's transparent slot, which may not exist.
func (p *paletteIndex) index(c color.RGBA) (byte, bool) {
	if c.A == 0 {
		if p.transparent < 0 {
			return 0, false
		}
		return byte(p.transparent), true
	}
	s := &p.colors[p.slot(c)]
	return s.index, s.color.A != 0
}

// canvasDiff describes how a target canvas differs from the canvas a viewer is
// currently looking at.
type canvasDiff struct {
	// diff is the smallest rectangle containing every differing pixel. An empty
	// rectangle means there is nothing to paint.
	diff image.Rectangle
	// erase is the smallest rectangle containing the differing pixels the target
	// needs transparent. Only a disposal of the previous frame can clear them.
	erase image.Rectangle
}

// diffCanvas compares target against canvas. Pixels within tol of each other don't differ.
func diffCanvas(target, canvas *gifcanvas.Canvas, tol int) canvasDiff {
	b := target.Rect.Intersect(canvas.Rect)
	if b.Empty() {
		return canvasDiff{}
	}

	var diff, erase rectBuilder
	width := b.Dx() * 4
	for y := b.Min.Y; y < b.Max.Y; y++ {
		trow := target.Pix[target.PixOffset(b.Min.X, y):][:width]
		crow := canvas.Pix[canvas.PixOffset(b.Min.X, y):][:width]
		if bytes.Equal(trow, crow) {
			continue
		}
		for x := range b.Dx() {
			t, c := trow[x*4:][:4], crow[x*4:][:4]
			want := color.RGBA{R: t[0], G: t[1], B: t[2], A: t[3]}
			have := color.RGBA{R: c[0], G: c[1], B: c[2], A: c[3]}
			if want == have || gifcanvas.ColorsWithin(want, have, tol) {
				continue
			}
			diff.add(b.Min.X+x, y)
			if want.A == 0 {
				erase.add(b.Min.X+x, y)
			}
		}
	}
	return canvasDiff{diff: diff.rect(), erase: erase.rect()}
}

// rectBuilder accumulates the bounding rectangle of a set of points.
type rectBuilder struct {
	minX, minY, maxX, maxY int
	any                    bool
}

func (r *rectBuilder) add(x, y int) {
	if !r.any {
		r.any = true
		r.minX, r.minY, r.maxX, r.maxY = x, y, x+1, y+1
		return
	}
	r.minX = min(r.minX, x)
	r.minY = min(r.minY, y)
	r.maxX = max(r.maxX, x+1)
	r.maxY = max(r.maxY, y+1)
}

func (r *rectBuilder) rect() image.Rectangle {
	if !r.any {
		return image.Rectangle{}
	}
	return image.Rect(r.minX, r.minY, r.maxX, r.maxY)
}

// matchFlags says whether a pixel of a delta frame could be left transparent because the
// canvas already shows its color. Pixels that are already transparent have no flags.
type matchFlags uint8

const (
	matchExact    matchFlags = 1 << iota // the canvas shows exactly the pixel's color
	matchTolerant                        // it does within Config.LossyTransparencyTolerance
)

// delta is the change from one canvas to the target, with everything the candidate
// frames for it are made from.
type delta struct {
	canvasDiff

	canvas *gifcanvas.Canvas
	// Pixels of the diff rectangle, row by row without padding, painted in full, and the
	// flags for each.
	painted []byte
	matches []matchFlags
}

// deltaBuilder builds delta frames, reusing its buffers from one to the next.
type deltaBuilder struct {
	cfg Config
	// scratch is what a viewer sees after the last frame that was finished.
	scratch *gifcanvas.Canvas
	// cleared holds the canvas with the previous frame cleared.
	cleared *gifcanvas.Canvas

	deltas [maxBases]delta // one for each basis
	best   sizeRace
	// sizers and matchers have one entry per worker. There are matchers only if there is a
	// Config.LossyColorTolerance.
	sizers   []lzwSizer
	matchers []lossyMatcher

	mu   sync.Mutex
	free [][]byte // buffers for candidates
}

func newDeltaBuilder(cfg Config, bounds image.Rectangle) *deltaBuilder {
	workers := cfg.Concurrency
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	workers = min(workers, maxBases*len(candidates))
	b := &deltaBuilder{
		cfg:     cfg,
		scratch: gifcanvas.NewRect(bounds),
		cleared: gifcanvas.NewRect(bounds),
		sizers:  make([]lzwSizer, workers),
	}
	if cfg.LossyColorTolerance > 0 {
		b.matchers = make([]lossyMatcher, workers)
	}
	return b
}

// candidate is one way of drawing a frame.
type candidate struct {
	method drawMethod
	match  matchFlags
}

type drawMethod int

const (
	paintAll      drawMethod = iota // leave no pixel transparent
	keepInput                       // keepFrameTransparency
	allMatching                     // applyTransparencyMaximal
	matchingRuns                    // applyTransparencyRunBased
	similarColors                   // lossyMatcher
)

// A tie between candidates goes to the first one here. The exact ones come first, which
// keeps the tolerance from producing a larger file than leaving it off.
var candidates = []candidate{
	{paintAll, matchExact},
	{keepInput, matchExact},
	{allMatching, matchExact},
	{matchingRuns, matchExact},
	{keepInput, matchTolerant},
	{allMatching, matchTolerant},
	{matchingRuns, matchTolerant},
	{similarColors, matchTolerant},
}

// basis is what a frame can be drawn over, depending on how the previous one is disposed of.
type basis struct {
	// disposal is that of the previous frame.
	disposal byte
	// canvas is what is then shown, except that clear is still to be cleared from it.
	canvas *gifcanvas.Canvas
	clear  image.Rectangle
}

// maxBases is the number of disposal methods.
const maxBases = 3

// minParallelPixels is the smallest frame worth starting goroutines for.
const minParallelPixels = 1 << 12

// build returns the smallest frame that shows target when composited over one of bases,
// and the index of that basis: the difference rectangle painted with the target's colors,
// with unchanged pixels made transparent where that compresses better. On a tie, the first
// basis wins. Only one of them can have something to clear. d must be the diffCanvas of
// target and the first one. orig is the input frame at this position, used only as a source
// of candidate transparency, and may be nil.
//
// A nil frame with ok true means there is nothing to paint. ok is false when there is no
// such frame: for every basis, a pixel would need erasing or the color of a pixel that has
// to be painted is missing from the palette, or the frame fails verification. This check is
// what keeps Optimize lossless.
func (b *deltaBuilder) build(d canvasDiff, target *gifcanvas.Canvas, bases []basis, orig *image.Paletted, pal *paletteIndex) (out *image.Paletted, index int, ok bool) {
	if d.erase.Empty() && d.diff.Empty() {
		return nil, 0, true
	}
	workers := len(b.sizers)
	if r := d.diff; r.Dx()*r.Dy() < minParallelPixels {
		workers = 1
	}

	tol := b.cfg.tolerance()
	var painted [maxBases]bool
	parallel(workers, len(bases), func(_, i int) {
		dl, base := &b.deltas[i], bases[i]
		dl.canvas = base.canvas
		if !base.clear.Empty() {
			b.cleared.CopyFrom(base.canvas)
			b.cleared.ClearRect(base.clear)
			dl.canvas = b.cleared
		}
		dl.canvasDiff = d
		if i > 0 {
			dl.canvasDiff = diffCanvas(target, dl.canvas, tol)
		}
		painted[i] = dl.erase.Empty() && dl.paint(target, pal, tol)
	})
	var usable []int
	for i := range bases {
		if !painted[i] {
			continue
		}
		if b.deltas[i].diff.Empty() {
			return nil, i, true
		}
		usable = append(usable, i)
	}
	if len(usable) == 0 {
		return nil, 0, false
	}

	b.race(workers, usable, orig, pal)
	winner, pix := b.best.winner()
	index = winner / len(candidates)
	out, ok = b.finish(&b.deltas[index], pix, target, pal)
	return out, index, ok
}

// finish turns the winning candidate for d into a frame, or returns false if the frame does
// not reproduce the target within the tolerance.
func (b *deltaBuilder) finish(d *delta, pix []byte, target *gifcanvas.Canvas, pal *paletteIndex) (*image.Paletted, bool) {
	result := image.NewPaletted(d.diff, pal.palette)
	copy(result.Pix, pix)
	b.scratch.CopyFrom(d.canvas)
	b.scratch.Composite(result)
	return result, b.scratch.EqualWithin(target, b.cfg.tolerance())
}

// paint fills in d.painted with the target's colors, and d.matches to go with it. It
// returns false if the palette lacks a color that has to be painted.
func (d *delta) paint(target *gifcanvas.Canvas, pal *paletteIndex, tol int) bool {
	r, canvas := d.diff, d.canvas
	dx, n := r.Dx(), r.Dx()*r.Dy()
	d.painted = slices.Grow(d.painted[:0], n)[:n]
	d.matches = slices.Grow(d.matches[:0], n)[:n]

	// Runs of one color are common, so caching the last lookup avoids most map lookups.
	var (
		lastColor color.RGBA
		lastIndex byte
		haveLast  bool
	)
	for y := range r.Dy() {
		tpix := target.Pix[target.PixOffset(r.Min.X, r.Min.Y+y):][:dx*4]
		cpix := canvas.Pix[canvas.PixOffset(r.Min.X, r.Min.Y+y):][:dx*4]
		row := d.painted[y*dx:][:dx]
		matches := d.matches[y*dx:][:dx]
		for x := range row {
			t, c := tpix[x*4:][:4], cpix[x*4:][:4]
			want := color.RGBA{R: t[0], G: t[1], B: t[2], A: t[3]}
			have := color.RGBA{R: c[0], G: c[1], B: c[2], A: c[3]}

			var match matchFlags
			switch {
			case want.A == 0:
			case want == have:
				match = matchExact | matchTolerant
			case gifcanvas.ColorsWithin(want, have, tol):
				match = matchTolerant
			}
			if !haveLast || want != lastColor {
				idx, ok := pal.index(want)
				if !ok {
					// The frame's palette may lack a color an earlier frame drew. If the
					// canvas already shows it, the pixel can be left alone.
					if pal.transparent >= 0 && match != 0 {
						row[x], matches[x] = byte(pal.transparent), 0
						continue
					}
					return false
				}
				lastColor, lastIndex, haveLast = want, idx, true
			}
			row[x], matches[x] = lastIndex, match
		}
	}
	return true
}

// race measures every candidate for the deltas of the given bases and leaves the smallest in
// b.best, numbered basis*len(candidates) + candidate.
func (b *deltaBuilder) race(workers int, bases []int, orig *image.Paletted, pal *paletteIndex) {
	available := b.available(pal)
	b.recycle(b.best.pix)
	b.best.reset()
	parallel(workers, len(bases)*len(available), func(worker, i int) {
		// From last to first, because the last are the most likely to win, and a large
		// candidate is abandoned sooner when there is a small one to compare it to.
		c := available[len(available)-1-i%len(available)]
		base := bases[i/len(available)]
		if base != bases[0] && candidates[c].method == similarColors {
			return // slow, and it almost never wins
		}
		d, index := &b.deltas[base], base*len(candidates)+c
		pix := b.buffer(len(d.painted))
		if !b.draw(worker, d, pix, candidates[c], orig, pal) {
			b.recycle(pix)
			return
		}
		im := &image.Paletted{Pix: pix, Stride: d.diff.Dx(), Rect: d.diff, Palette: pal.palette}
		if size, ok := b.sizers[worker].imageSize(im, func() int { return b.best.limit(index) }); ok {
			pix = b.best.enter(index, size, pix)
		}
		b.recycle(pix)
	})
}

// available returns the indices of the candidates to try, in order.
func (b *deltaBuilder) available(pal *paletteIndex) []int {
	var available []int
	for i, c := range candidates {
		switch {
		case c.method == similarColors:
			if b.cfg.LossyColorTolerance <= 0 {
				continue
			}
		case c.method != paintAll && !b.canSkip(pal), c.match == matchTolerant && b.cfg.tolerance() <= 0:
			continue
		}
		available = append(available, i)
	}
	if b.cfg.DisableFrameCompressibilityCheck {
		available = available[len(available)-1:]
	}
	return available
}

// canSkip reports whether pixels that match the canvas may be left transparent.
func (b *deltaBuilder) canSkip(pal *paletteIndex) bool {
	return pal.transparent >= 0 && !b.cfg.DisableTransparencyBetweenFrames
}

// buffer returns n bytes with any contents.
func (b *deltaBuilder) buffer(n int) []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	var buf []byte
	if last := len(b.free) - 1; last >= 0 {
		buf, b.free = b.free[last], b.free[:last]
	}
	return slices.Grow(buf[:0], n)[:n]
}

// recycle makes buf available again. It may be nil.
func (b *deltaBuilder) recycle(buf []byte) {
	if buf == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.free = append(b.free, buf)
}

// draw sets out to the pixels of candidate c, or returns false if it would be the same as
// painting everything.
func (b *deltaBuilder) draw(worker int, d *delta, out []byte, c candidate, orig *image.Paletted, pal *paletteIndex) bool {
	switch c.method {
	case paintAll:
		copy(out, d.painted)
	case keepInput:
		return d.keepFrameTransparency(out, orig, byte(pal.transparent), c.match)
	case allMatching:
		applyTransparencyMaximal(out, d.painted, d.matches, byte(pal.transparent), c.match)
	case matchingRuns:
		applyTransparencyRunBased(out, d.painted, d.matches, d.diff.Dx(), byte(pal.transparent), c.match)
	case similarColors:
		b.matchers[worker].draw(out, d, pal, b.cfg.LossyColorTolerance, b.canSkip(pal))
	}
	return true
}

// keepFrameTransparency sets out to d.painted, made transparent wherever orig is and the
// pixel matches. It returns false when there is no such pixel.
//
// The input's transparency often comes from an encoder that already optimized the
// frame, and tends to beat the heuristics.
func (d *delta) keepFrameTransparency(out []byte, orig *image.Paletted, tc byte, match matchFlags) bool {
	if orig == nil {
		return false
	}
	r := d.diff
	common := r.Intersect(orig.Rect)
	if common.Empty() {
		return false
	}
	var transparent [256]bool
	for i, c := range orig.Palette {
		transparent[i] = isColorTransparent(c)
	}

	copy(out, d.painted)
	found := false
	for y := common.Min.Y; y < common.Max.Y; y++ {
		in := orig.Pix[orig.PixOffset(common.Min.X, y):][:common.Dx()]
		off := (y-r.Min.Y)*r.Dx() + common.Min.X - r.Min.X
		row, matches := out[off:][:len(in)], d.matches[off:][:len(in)]
		for x, idx := range in {
			if transparent[idx] && matches[x]&match != 0 {
				row[x] = tc
				found = true
			}
		}
	}
	return found
}

// expandFrame grows frame's rectangle to cover need, filling the added pixels so
// they don't change what is rendered. This lets a DisposalBackground clear more than
// the frame paints (gifsicle's expand_difference_bounds). canvas must be what the
// viewer sees while frame is displayed.
//
// ok is false when the fill cannot be expressed with frame's palette.
func expandFrame(frame *image.Paletted, need image.Rectangle, canvas *gifcanvas.Canvas, pal *paletteIndex) (*image.Paletted, bool) {
	r := frame.Rect.Union(need).Intersect(canvas.Rect)
	if r == frame.Rect {
		return frame, true
	}

	out := image.NewPaletted(r, frame.Palette)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			var v byte
			switch {
			case (image.Point{X: x, Y: y}).In(frame.Rect):
				v = frame.Pix[frame.PixOffset(x, y)]
			case pal.transparent >= 0:
				// Leaves the canvas unchanged and compresses well.
				v = byte(pal.transparent)
			default:
				idx, ok := pal.index(canvas.RGBAAt(x, y))
				if !ok {
					return nil, false
				}
				v = idx
			}
			out.Pix[out.PixOffset(x, y)] = v
		}
	}
	return out, true
}

// fillerFrame returns a 1x1 frame that doesn't change what is rendered, for a frame
// that has nothing to paint but must still be emitted. For example, a disposal only
// takes effect when the next frame is displayed, so a pending clear needs a frame
// after it.
//
// canvas is what the frame is drawn over. If it differs from target, which happens when
// every difference is within the tolerance, the frame paints one differing pixel, so
// that it still shows something new. ok is false if the palette has no color for that.
func fillerFrame(target, canvas *gifcanvas.Canvas, pal *paletteIndex) (*image.Paletted, bool) {
	b := target.Rect
	if b.Empty() {
		return nil, false
	}
	if d := diffCanvas(target, canvas, 0).diff; !d.Empty() {
		for y := d.Min.Y; y < d.Max.Y; y++ {
			for x := d.Min.X; x < d.Max.X; x++ {
				c := target.RGBAAt(x, y)
				if c.A == 0 || c == canvas.RGBAAt(x, y) {
					continue
				}
				if idx, ok := pal.index(c); ok {
					return onePixelFrame(x, y, pal.palette, idx), true
				}
			}
		}
		return nil, false
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := target.RGBAAt(x, y)
			if c.A == 0 {
				continue
			}
			idx, ok := pal.index(c)
			if !ok {
				continue
			}
			return onePixelFrame(x, y, pal.palette, idx), true
		}
	}
	// The canvas is blank, so use a transparent pixel.
	if pal.transparent < 0 {
		return nil, false
	}
	return onePixelFrame(b.Min.X, b.Min.Y, pal.palette, byte(pal.transparent)), true
}

func onePixelFrame(x, y int, pal color.Palette, idx byte) *image.Paletted {
	im := image.NewPaletted(image.Rect(x, y, x+1, y+1), pal)
	im.Pix[0] = idx
	return im
}

// maxDelay is the longest delay a GIF frame can store.
const maxDelay = math.MaxUint16

// canMergeDelays reports whether one frame with the delay a+b plays for as long as two
// frames with the delays a and b.
func canMergeDelays(a, b int) bool {
	return a+b <= maxDelay &&
		gifcanvas.BrowserDelay(a+b) == gifcanvas.BrowserDelay(a)+gifcanvas.BrowserDelay(b)
}

// chain is the input animation passed to deltaChain.
type chain struct {
	frames []*image.Paletted
	// delays and disposal have one entry per frame. disposal must already be
	// normalized to DisposalNone, DisposalBackground or DisposalPrevious.
	delays   []int
	disposal []byte
	// transparent[i] is the transparent palette index of frames[i], or -1.
	transparent []int
	// bounds is the part of the logical screen the frames cover. Nothing outside it is
	// ever painted, so the canvases don't include the rest.
	bounds image.Rectangle
	cfg    Config
}

// deltaChain rewrites the animation as frames that each paint only what changed since
// the previous one, choosing a disposal method per frame.
//
// A nil images result means the animation cannot be expressed this way (see
// deltaBuilder.build) and the caller must leave the frames unchanged. The error is
// ctx.Err(), which is checked before each frame.
//
// It allocates at most six canvases regardless of frame count, or seven with a tolerance.
func deltaChain(ctx context.Context, c chain) (images []*image.Paletted, delays []int, disposal []byte, err error) {
	images, delays, disposal, err = buildChain(ctx, c)
	if images == nil && err == nil && c.cfg.tolerance() > 0 {
		// A wrong color can need repainting in a frame whose palette lacks the right one.
		c.cfg.LossyTransparencyTolerance, c.cfg.LossyColorTolerance = 0, 0
		return buildChain(ctx, c)
	}
	return images, delays, disposal, err
}

// buildChain is deltaChain without the second attempt.
func buildChain(ctx context.Context, c chain) (images []*image.Paletted, delays []int, disposal []byte, err error) {
	// target is what a viewer must see while the current input frame is displayed,
	// following the input's disposal methods.
	target := gifcanvas.NewRect(c.bounds)
	// saved is the pre-frame canvas an input DisposalPrevious restores, allocated
	// only if some frame asks for that.
	var saved *gifcanvas.Canvas
	// canvas is what the frames emitted so far actually render.
	canvas := gifcanvas.NewRect(c.bounds)
	// before is what canvas was before the last of those frames was drawn, which is what a
	// DisposalPrevious on it would restore.
	var before *gifcanvas.Canvas
	if !c.cfg.DisableDisposalSelection {
		before = gifcanvas.NewRect(c.bounds)
	}
	builder := newDeltaBuilder(c.cfg, c.bounds)
	// shown is the target of the previous input frame. With a tolerance, canvas can
	// differ from it, so an unchanged frame has to be recognized by comparing targets.
	var shown *gifcanvas.Canvas
	tol := c.cfg.tolerance()
	if tol > 0 {
		shown = gifcanvas.NewRect(c.bounds)
	}
	// pals[i] is the palette lookup for images[i], needed to expand that frame.
	var pals []*paletteIndex

	for i, frame := range c.frames {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		if c.disposal[i] == gif.DisposalPrevious {
			if saved == nil {
				saved = gifcanvas.NewRect(c.bounds)
			}
			saved.CopyFrom(target)
		}
		target.Composite(frame)

		unchanged := canvas.Equal(target)
		if shown != nil {
			repeated := shown.Equal(target)
			if unchanged && !repeated && len(images) > 0 {
				// The tolerance left the canvas showing exactly this frame while the
				// previous one was displayed, so the change between them would be lost.
				// This is rare enough to do without the tolerance.
				return nil, nil, nil, nil
			}
			unchanged = repeated
			shown.CopyFrom(target)
		}

		// Nothing changed, so merge this frame's delay into the previous one. This
		// also collapses runs of identical frames. An unchanged frame has nothing to
		// erase, so this can be checked before handling clears.
		if unchanged && len(images) > 0 {
			last := len(images) - 1
			if canMergeDelays(delays[last], c.delays[i]) {
				delays[last] += c.delays[i]
			} else {
				// The previous frame's palette always has an entry for this: a color
				// that frame left on the canvas, or a transparent one.
				filler, ok := fillerFrame(canvas, canvas, pals[last])
				if !ok {
					return nil, nil, nil, nil
				}
				images = append(images, filler)
				delays = append(delays, c.delays[i])
				disposal = append(disposal, gif.DisposalNone)
				pals = append(pals, pals[last])
				if before != nil {
					before.CopyFrom(canvas)
				}
			}
			advanceTarget(target, saved, frame, c.disposal[i])
			continue
		}

		pal := newPaletteIndex(frame.Palette, c.transparent[i])
		d := diffCanvas(target, canvas, tol)

		// The previous frame can be left in place, cleared, or taken back. Pixels the target
		// needs transparent rule out the first. For the second, that frame is grown to
		// cover them.
		last := len(images) - 1
		bases := append(make([]basis, 0, maxBases), basis{disposal: gif.DisposalNone, canvas: canvas})
		var grown *image.Paletted
		if last >= 0 && (before != nil || !d.erase.Empty()) {
			var ok bool
			if grown, ok = expandFrame(images[last], d.erase, canvas, pals[last]); ok {
				bases = append(bases, basis{disposal: gif.DisposalBackground, canvas: canvas, clear: grown.Rect})
			}
		}
		// Taking back the first frame would be the same as clearing it, and decoders don't
		// agree on what that does.
		if last >= 1 && before != nil {
			bases = append(bases, basis{disposal: gif.DisposalPrevious, canvas: before})
		}

		out, index, ok := builder.build(d, target, bases, frame, pal)
		if !ok {
			return nil, nil, nil, nil
		}
		switch base := bases[index]; base.disposal {
		case gif.DisposalBackground:
			images[last], disposal[last] = grown, gif.DisposalBackground
			canvas.ClearRect(grown.Rect)
		case gif.DisposalPrevious:
			disposal[last] = gif.DisposalPrevious
			canvas.CopyFrom(before)
		}

		if out == nil {
			// Nothing to paint, but the frame is still needed: it carries a delay, or the
			// previous frame's disposal is what makes the change. This also happens when
			// every pixel is within the tolerance. Only without a disposal does the filler
			// have to show something new itself.
			over := canvas
			if index > 0 {
				over = target
			}
			if out, ok = fillerFrame(target, over, pal); !ok {
				return nil, nil, nil, nil
			}
		}

		if before != nil {
			before.CopyFrom(canvas)
		}
		canvas.Composite(out)
		images = append(images, out)
		delays = append(delays, c.delays[i])
		disposal = append(disposal, gif.DisposalNone)
		pals = append(pals, pal)

		advanceTarget(target, saved, frame, c.disposal[i])
	}

	if len(images) == 0 {
		// Unreachable: a redundant frame is only dropped when an earlier one was
		// emitted, and the first frame falls back to a filler.
		return nil, nil, nil, nil
	}
	return images, delays, disposal, nil
}

// advanceTarget applies an input frame's disposal method to target, readying it for
// the next input frame. It mirrors gifcanvas.Frames.
func advanceTarget(target, saved *gifcanvas.Canvas, frame *image.Paletted, disposal byte) {
	switch disposal {
	case gif.DisposalBackground:
		target.ClearRect(frame.Rect)
	case gif.DisposalPrevious:
		target.CopyFrom(saved)
	}
}
