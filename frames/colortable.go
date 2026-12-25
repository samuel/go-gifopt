package frames

import (
	"context"
	"image"
	"image/color"
	"image/gif"
	"math"
	"math/bits"
	"runtime"
	"slices"
	"sync/atomic"

	"samuelks.com/gifopt/internal/gifpix"
)

// maxColors is the most entries a GIF color table can have.
const maxColors = 256

// frameColors is what choosing a color table for a frame needs to know about it.
type frameColors struct {
	// indices are the palette entries of the opaque colors the frame's pixels use, in
	// order, and colors those colors.
	indices []byte
	colors  []color.RGBA
	// transparent is the frame's transparent entry, or -1, and usesTransparent whether
	// any pixel has it. The entry is kept either way, because some decoders clear a frame
	// that has none to the background color.
	transparent     int
	usesTransparent bool
}

func newFrameColors(im *image.Paletted) frameColors {
	f := frameColors{transparent: findTransparentColor(im.Palette)}
	for i, count := range paletteUseCounts(im) {
		switch {
		case count == 0:
		case isColorTransparent(im.Palette[i]):
			f.usesTransparent = true
		default:
			f.indices = append(f.indices, byte(i))
			f.colors = append(f.colors, color.RGBAModel.Convert(im.Palette[i]).(color.RGBA)) //nolint:forcetypeassert // RGBAModel always returns RGBA.
		}
	}
	return f
}

// recoloring is a palette for a frame and where its pixels move to in it.
type recoloring struct {
	palette color.Palette
	remap   [maxColors]byte
	// litWidth is how many bits the pixels are then coded at.
	litWidth int
	// tableSize is how many bytes the frame's own color table takes, 0 when it uses the
	// global one.
	tableSize int
}

// newRecoloring returns a recoloring of f that moves each color it uses to the entry in
// indices, and transparent pixels to the entry transparent.
func newRecoloring(f *frameColors, palette color.Palette, indices []byte, transparent byte) *recoloring {
	r := &recoloring{palette: palette}
	for i := range r.remap {
		r.remap[i] = transparent
	}
	var highest byte
	if f.usesTransparent {
		highest = transparent
	}
	for k, i := range f.indices {
		r.remap[i] = indices[k]
		highest = max(highest, indices[k])
	}
	// As gifpix.LitWidth would find once the pixels are renumbered.
	r.litWidth = max(bits.Len8(highest), 2)
	return r
}

// apply sets out to pix renumbered. They can be the same slice.
func (r *recoloring) apply(out, pix []byte) {
	for i, v := range pix {
		out[i] = r.remap[v]
	}
}

// localTable returns the smallest palette for im alone.
func localTable(im *image.Paletted, f *frameColors) *recoloring {
	indices := make([]byte, len(f.indices))
	palette := make(color.Palette, len(f.indices), len(f.indices)+1)
	for k, i := range f.indices {
		indices[k] = byte(k)
		palette[k] = im.Palette[i]
	}
	if f.transparent >= 0 {
		palette = append(palette, im.Palette[f.transparent])
	}
	if len(palette) == 0 {
		palette = color.Palette{im.Palette[0]} // a frame without pixels
	}
	r := newRecoloring(f, palette, indices, byte(len(f.indices)))
	r.tableSize = colorTableSize(len(palette))
	return r
}

// colorTableSize returns how many bytes a color table for n colors takes.
func colorTableSize(n int) int {
	return 3 * paddedPaletteLen(n)
}

// globalTable is a color table several frames share.
type globalTable struct {
	palette color.Palette
	index   map[color.RGBA]byte // of every opaque color
	// transparent is the transparent entry, or -1. Most tables have no need of one: a
	// frame's transparent entry is never drawn, so encoders let it differ from the global
	// table, and a frame can use the entry of any color it does not have.
	transparent int
}

// buildGlobalTable chooses colors for a global table, aiming to save as many bytes of local
// tables as possible. It returns nil when no frame has any colors.
//
// Frames are added one at a time, best first, with all of their colors. The best is the one
// with the largest local table for the colors it adds to the global one, weighted by how
// many frames have those colors, so that an odd frame is not preferred to many alike.
func buildGlobalTable(ims []*image.Paletted, frames []frameColors, local []*recoloring) *globalTable {
	frequency := map[color.RGBA]int{}
	pending := make([]int, 0, len(frames))
	for i, f := range frames {
		for _, c := range f.colors {
			frequency[c]++
		}
		if len(f.colors) > 0 {
			pending = append(pending, i)
		}
	}

	t := &globalTable{index: map[color.RGBA]byte{}, transparent: -1}
	var added []int
	for {
		best, bestScore := -1, 0.0
		remaining := pending[:0]
		for _, i := range pending {
			missing, frequencies := 0, 0
			for _, c := range frames[i].colors {
				if _, ok := t.index[c]; !ok {
					missing++
					frequencies += frequency[c]
				}
			}
			if missing == 0 {
				added = append(added, i)
				continue
			}
			if len(t.palette)+missing > maxColors {
				continue // and it never will fit
			}
			remaining = append(remaining, i)
			score := float64(local[i].tableSize) * float64(frequencies) / float64(missing*missing)
			if score > bestScore {
				best, bestScore = i, score
			}
		}
		pending = remaining
		if best < 0 {
			break
		}
		for k, c := range frames[best].colors {
			if _, ok := t.index[c]; !ok {
				t.index[c] = byte(len(t.palette))
				t.palette = append(t.palette, ims[best].Palette[frames[best].indices[k]])
			}
		}
	}
	if len(t.palette) == 0 {
		return nil
	}

	// A frame with every color of the table and a transparent entry needs one more. A full
	// table has no such frame, since a frame cannot have more entries than that either.
	if n := len(t.palette); n < maxColors {
		for _, i := range added {
			if f := &frames[i]; f.transparent >= 0 && len(f.colors) == n {
				t.transparent = n
				t.palette = append(t.palette, ims[i].Palette[f.transparent])
				break
			}
		}
	}
	return t
}

// recolor returns how a frame can use the table, or nil if it cannot.
func (t *globalTable) recolor(im *image.Paletted, f *frameColors) *recoloring {
	palette := t.palette
	indices := make([]byte, len(f.colors))
	var taken [maxColors]bool
	for k, c := range f.colors {
		i, ok := t.index[c]
		if !ok {
			return nil
		}
		indices[k] = i
		taken[i] = true
	}
	free := 0
	if f.transparent >= 0 {
		// The lowest free entry, which keeps the literal width down.
		for free < len(palette) && taken[free] {
			free++
		}
		if free == len(palette) {
			return nil
		}
		if free != t.transparent {
			palette = slices.Clone(palette)
			palette[free] = im.Palette[f.transparent]
		}
	}
	return newRecoloring(f, palette, indices, byte(free))
}

// setColorTables gives every frame the color table that makes the file smallest: the
// global one, whose colors it chooses, or one with only the colors the frame uses. It
// changes palettes and renumbers pixels but not what is rendered.
//
// If ctx is done first, it returns ctx.Err() and leaves the frames alone.
func setColorTables(ctx context.Context, g *gif.GIF, cfg Config) error {
	frames := make([]frameColors, len(g.Image))
	tables := make([]*recoloring, len(g.Image))
	for i, im := range g.Image {
		if err := ctx.Err(); err != nil {
			return err
		}
		frames[i] = newFrameColors(im)
		tables[i] = localTable(im, &frames[i])
	}

	g.Config.ColorModel = nil
	if global := buildGlobalTable(g.Image, frames, tables); global != nil {
		shared, saved := shareTable(ctx, g.Image, frames, tables, global, cfg)
		if err := ctx.Err(); err != nil {
			return err
		}
		if saved >= colorTableSize(len(global.palette)) {
			tables = shared
			g.Config.ColorModel = global.palette
		}
	}

	for i, im := range g.Image {
		im.Palette = tables[i].palette
		dx := im.Rect.Dx()
		for y := im.Rect.Min.Y; y < im.Rect.Max.Y; y++ {
			row := im.Pix[im.PixOffset(im.Rect.Min.X, y):][:dx]
			tables[i].apply(row, row)
		}
	}
	return nil
}

// shareTable moves every frame that gets smaller by it from its local table to global. It
// returns the table to use for each frame, and how many bytes that saves before counting
// the global table itself. The result is incomplete if ctx is done.
func shareTable(ctx context.Context, ims []*image.Paletted, frames []frameColors, local []*recoloring, global *globalTable, cfg Config) ([]*recoloring, int) {
	workers := cfg.Concurrency
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	workers = min(workers, len(ims))
	sizers := make([]lzwSizer, workers)
	size := func(worker int, r *recoloring, pix []byte) int {
		out := make([]byte, len(pix))
		r.apply(out, pix)
		n, _ := sizers[worker].size(out, r.litWidth, func() int { return math.MaxInt })
		return n
	}

	tables := slices.Clone(local)
	var total atomic.Int64
	parallel(workers, len(ims), func(worker, i int) {
		if ctx.Err() != nil {
			return
		}
		r := global.recolor(ims[i], &frames[i])
		if r == nil {
			return
		}
		saved := local[i].tableSize
		// The numbering of the colors only matters to the size of the pixels when it
		// changes the literal width.
		if r.litWidth != local[i].litWidth && !cfg.DisableFrameCompressibilityCheck {
			pix := gifpix.Pix(ims[i])
			saved += size(worker, local[i], pix) - size(worker, r, pix)
		}
		if saved >= 0 {
			tables[i] = r
			total.Add(int64(saved))
		}
	})
	return tables, int(total.Load())
}
