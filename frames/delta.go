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
	// rectangle means the canvas already shows the target.
	diff image.Rectangle
	// erase is the smallest rectangle containing the differing pixels the target
	// needs transparent. Only a DisposalBackground on the previous frame can clear
	// them.
	erase image.Rectangle
}

// diffCanvas compares target against canvas.
func diffCanvas(target, canvas *gifcanvas.Canvas) canvasDiff {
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
			o := x * 4
			if trow[o] == crow[o] && trow[o+1] == crow[o+1] && trow[o+2] == crow[o+2] && trow[o+3] == crow[o+3] {
				continue
			}
			diff.add(b.Min.X+x, y)
			if trow[o+3] == 0 {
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

	// plain is the delta from the canvas as it is, and afterClear from cleared. races has
	// one race for each, though they share the first one when they can.
	plain, afterClear delta
	races             [2]sizeRace
	// sizers has one entry per worker.
	sizers []lzwSizer

	mu   sync.Mutex
	free [][]byte // buffers for candidates
}

func newDeltaBuilder(cfg Config, bounds image.Rectangle) *deltaBuilder {
	workers := cfg.Concurrency
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	return &deltaBuilder{
		cfg:     cfg,
		scratch: gifcanvas.NewRect(bounds),
		cleared: gifcanvas.NewRect(bounds),
		sizers:  make([]lzwSizer, min(workers, 2*len(candidates))),
	}
}

// candidate is one way of choosing which matching pixels of a frame to leave
// transparent.
type candidate struct {
	method transparencyMethod
	match  matchFlags
}

type transparencyMethod int

const (
	paintAll     transparencyMethod = iota // leave no pixel transparent
	keepInput                              // keepFrameTransparency
	allMatching                            // applyTransparencyMaximal
	matchingRuns                           // applyTransparencyRunBased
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
}

// minParallelPixels is the smallest frame worth starting goroutines for.
const minParallelPixels = 1 << 12

// build returns the frame that turns canvas into target when composited over it:
// the difference rectangle painted with the target's colors, with unchanged pixels
// made transparent where that compresses better. d must be diffCanvas(target, canvas).
// orig is the input frame at this position, used only as a source of candidate
// transparency, and may be nil.
//
// If prev is not empty, it is the rectangle of the previous frame, and build also tries
// clearing it first. clearPrev reports whether that came out smaller, in which case the
// returned frame needs it.
//
// A nil frame with ok true means there is nothing to paint. ok is false when there is no
// such frame: a pixel would need erasing, the color of a pixel that has to be painted is
// missing from the palette, or the frame fails verification. This check is what keeps
// Optimize lossless.
func (b *deltaBuilder) build(d canvasDiff, target, canvas *gifcanvas.Canvas, prev image.Rectangle, orig *image.Paletted, pal *paletteIndex) (out *image.Paletted, clearPrev, ok bool) {
	if !d.erase.Empty() {
		return nil, false, false
	}
	if d.diff.Empty() {
		return nil, false, true
	}
	workers := len(b.sizers)
	if d.diff.Dx()*d.diff.Dy() < minParallelPixels {
		workers = 1
	}

	deltas := []*delta{&b.plain}
	if !prev.Empty() {
		deltas = append(deltas, &b.afterClear)
	}
	var painted [2]bool
	parallel(workers, len(deltas), func(_, i int) {
		dl := deltas[i]
		if i == 0 {
			dl.canvas, dl.canvasDiff = canvas, d
		} else {
			b.cleared.CopyFrom(canvas)
			b.cleared.ClearRect(prev)
			dl.canvas, dl.canvasDiff = b.cleared, diffCanvas(target, b.cleared)
		}
		painted[i] = dl.erase.Empty() && !dl.diff.Empty() && dl.paint(target, pal, b.cfg.LossyTransparencyTolerance)
	})
	if !painted[0] {
		return nil, false, false
	}
	if !painted[1] {
		deltas = deltas[:1]
	}

	if b.cfg.LossyTransparencyTolerance > 0 {
		return b.buildTolerant(workers, deltas, target, orig, pal)
	}
	b.race(workers, deltas, true, orig, pal)
	index, size, pix := b.races[0].winner()
	if index >= len(candidates) {
		if out, _, ok := b.finish(deltas[1], pix, size, target, pal); ok {
			return out, true, true
		}
		// Unreachable, because an exact delta always reproduces the target.
		b.race(workers, deltas[:1], true, orig, pal)
		_, size, pix = b.races[0].winner()
	}
	out, _, ok = b.finish(deltas[0], pix, size, target, pal)
	return out, false, ok
}

// buildTolerant is the rest of build for when there is a tolerance. The best frame of each
// delta can still shrink when it is trimmed, so they are only compared after that.
func (b *deltaBuilder) buildTolerant(workers int, deltas []*delta, target *gifcanvas.Canvas, orig *image.Paletted, pal *paletteIndex) (out *image.Paletted, clearPrev, ok bool) {
	b.race(workers, deltas, false, orig, pal)
	canvas := deltas[0].canvas
	_, size, pix := b.races[0].winner()
	out, size, ok = b.finish(deltas[0], pix, size, target, pal)
	if !ok || out == nil {
		return nil, false, ok
	}
	// A tolerant frame can paint only pixels that already matched, but it has to show
	// something new.
	if b.scratch.Equal(canvas) {
		return nil, false, true
	}
	if len(deltas) > 1 {
		_, altSize, pix := b.races[1].winner()
		alt, altSize, altOK := b.finish(deltas[1], pix, altSize, target, pal)
		if altOK && alt != nil && altSize < size && !b.scratch.Equal(canvas) {
			return alt, true, true
		}
	}
	return out, false, true
}

// finish turns the winning candidate for d into a frame and verifies it. The result is as
// for build, with the frame's estimated compressed size, given that of pix.
func (b *deltaBuilder) finish(d *delta, pix []byte, size int, target *gifcanvas.Canvas, pal *paletteIndex) (_ *image.Paletted, _ int, ok bool) {
	result := image.NewPaletted(d.diff, pal.palette)
	copy(result.Pix, pix)

	// Without a tolerance no trim is needed: every edge of d.diff holds a differing
	// pixel, and those are always painted. A tolerance can leave an edge pixel
	// transparent, so the rectangle has to be re-tightened.
	tol := b.cfg.LossyTransparencyTolerance
	if tol > 0 {
		r := minOpaqueRect(result)
		if r.Empty() {
			// Every pixel was within tolerance. The caller emits a filler frame.
			return nil, 0, true
		}
		if r != result.Rect {
			result = result.SubImage(r).(*image.Paletted) //nolint:forcetypeassert // SubImage of a *image.Paletted is always one
			size, _ = b.sizers[0].imageSize(result, func() int { return math.MaxInt })
		}
	}

	// Verify the frame reproduces the target, within the tolerance if there is one.
	b.scratch.CopyFrom(d.canvas)
	b.scratch.Composite(result)
	if !b.scratch.EqualWithin(target, tol) {
		return nil, 0, false
	}
	return result, size, true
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
					if pal.transparent >= 0 && want == have {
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

// race measures every candidate for each delta and leaves the smallest in b.races: in the
// first one if shared, where the candidates for a second delta are numbered from
// len(candidates), or else in one for each delta.
func (b *deltaBuilder) race(workers int, deltas []*delta, shared bool, orig *image.Paletted, pal *paletteIndex) {
	available := candidates
	switch {
	case b.cfg.DisableTransparencyBetweenFrames || pal.transparent < 0:
		available = candidates[:1]
	case b.cfg.LossyTransparencyTolerance <= 0:
		available = candidates[:4]
	}
	first := 0
	if b.cfg.DisableFrameCompressibilityCheck {
		first = len(available) - 1
	}

	for i := range b.races {
		b.recycle(b.races[i].pix)
		b.races[i].reset()
	}
	perDelta := len(available) - first
	parallel(workers, len(deltas)*perDelta, func(worker, i int) {
		// From last to first, because the last are the most likely to win, and a large
		// candidate is abandoned sooner when there is a small one to compare it to.
		c := len(available) - 1 - i%perDelta
		d, race, index := deltas[i/perDelta], &b.races[0], c
		if i >= perDelta {
			if shared {
				index += len(candidates)
			} else {
				race = &b.races[1]
			}
		}
		pix := b.buffer(len(d.painted))
		if !d.draw(pix, available[c], orig, pal) {
			b.recycle(pix)
			return
		}
		im := &image.Paletted{Pix: pix, Stride: d.diff.Dx(), Rect: d.diff, Palette: pal.palette}
		if size, ok := b.sizers[worker].imageSize(im, func() int { return race.limit(index) }); ok {
			pix = race.enter(index, size, pix)
		}
		b.recycle(pix)
	})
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
func (d *delta) draw(out []byte, c candidate, orig *image.Paletted, pal *paletteIndex) bool {
	switch c.method {
	case paintAll:
		copy(out, d.painted)
	case keepInput:
		return d.keepFrameTransparency(out, orig, byte(pal.transparent), c.match)
	case allMatching:
		applyTransparencyMaximal(out, d.painted, d.matches, byte(pal.transparent), c.match)
	case matchingRuns:
		applyTransparencyRunBased(out, d.painted, d.matches, d.diff.Dx(), byte(pal.transparent), c.match)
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
// that it still shows something new.
func fillerFrame(target, canvas *gifcanvas.Canvas, pal *paletteIndex) (*image.Paletted, bool) {
	b := target.Rect
	if b.Empty() {
		return nil, false
	}
	if d := diffCanvas(target, canvas).diff; !d.Empty() {
		// The top row of the rectangle always holds a differing pixel.
		for x := d.Min.X; x < d.Max.X; x++ {
			c := target.RGBAAt(x, d.Min.Y)
			if c == canvas.RGBAAt(x, d.Min.Y) {
				continue
			}
			if idx, ok := pal.index(c); ok {
				return onePixelFrame(x, d.Min.Y, pal.palette, idx), true
			}
		}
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
// It allocates at most five canvases regardless of frame count, or six with a tolerance.
func deltaChain(ctx context.Context, c chain) (images []*image.Paletted, delays []int, disposal []byte, err error) {
	// target is what a viewer must see while the current input frame is displayed,
	// following the input's disposal methods.
	target := gifcanvas.NewRect(c.bounds)
	// saved is the pre-frame canvas an input DisposalPrevious restores, allocated
	// only if some frame asks for that.
	var saved *gifcanvas.Canvas
	// canvas is what the frames emitted so far actually render.
	canvas := gifcanvas.NewRect(c.bounds)
	builder := newDeltaBuilder(c.cfg, c.bounds)
	// shown is the target of the previous input frame. With a tolerance, canvas can
	// differ from it, so an unchanged frame has to be recognized by comparing targets.
	var shown *gifcanvas.Canvas
	if c.cfg.LossyTransparencyTolerance > 0 {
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

		d := diffCanvas(target, canvas)

		unchanged := d.diff.Empty()
		if shown != nil {
			repeated := shown.Equal(target)
			if unchanged && !repeated && len(images) > 0 {
				// The tolerance left the canvas showing exactly this frame while the
				// previous one was displayed, so the change between them would be lost.
				// This is rare enough to do without the tolerance.
				c.cfg.LossyTransparencyTolerance = 0
				return deltaChain(ctx, c)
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
			}
			advanceTarget(target, saved, frame, c.disposal[i])
			continue
		}

		pal := newPaletteIndex(frame.Palette, c.transparent[i])

		// Pixels the target needs transparent can only be cleared by the previous
		// frame's disposal. Grow that frame to cover them and set it to
		// DisposalBackground, then recompute the diff so anything else the clear
		// removed is repainted.
		forcedClear := false
		if !d.erase.Empty() {
			if len(images) == 0 {
				// Unreachable: the canvas starts fully transparent.
				return nil, nil, nil, nil
			}
			last := len(images) - 1
			grown, ok := expandFrame(images[last], d.erase, canvas, pals[last])
			if !ok {
				return nil, nil, nil, nil
			}
			images[last] = grown
			disposal[last] = gif.DisposalBackground
			canvas.ClearRect(grown.Rect)
			forcedClear = true
			d = diffCanvas(target, canvas)
		}

		// Also try clearing the previous frame, and keep whichever compresses smaller.
		var prev image.Rectangle
		if !forcedClear && !c.cfg.DisableDisposalSelection && len(images) > 0 {
			prev = images[len(images)-1].Rect
		}
		out, clearPrev, ok := builder.build(d, target, canvas, prev, frame, pal)
		if !ok {
			return nil, nil, nil, nil
		}
		if clearPrev {
			last := len(images) - 1
			disposal[last] = gif.DisposalBackground
			canvas.ClearRect(images[last].Rect)
		}

		if out == nil {
			// Nothing to paint, but the frame is still needed: it carries a delay or
			// a pending clear. This also happens when every pixel is within the
			// tolerance.
			if out, ok = fillerFrame(target, canvas, pal); !ok {
				return nil, nil, nil, nil
			}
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
