package giftest

import (
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	"math/rand/v2"
)

// choices makes the decisions behind a random GIF. Structural ones are read from the
// fuzzer's input, one byte each, so that mutating a byte changes one decision. Pixels
// and colors, and structure once the input runs out, come from the generator it seeds.
type choices struct {
	data []byte
	rnd  *rand.Rand
}

// pick returns a structural choice in [0,n), for n up to 256.
func (c *choices) pick(n int) int {
	if len(c.data) == 0 {
		return c.rnd.IntN(n)
	}
	v := int(c.data[0]) % n
	c.data = c.data[1:]
	return v
}

// RandomInput returns input for Random that leaves every choice to the given seed.
func RandomInput(seed uint64) []byte {
	return binary.LittleEndian.AppendUint64(nil, seed)
}

// Random builds a small animation from data: up to 8 bytes of seed, then structural
// choices. Every input gives a valid, encodable GIF, and equal inputs give equal GIFs.
//
// It favors what is hard for the optimizer: palettes with no room for another entry,
// too many colors to share one, duplicate and transparent entries, colors a small
// tolerance apart, frames that repeat, every disposal method, and delays at the limits.
func Random(data []byte) *gif.GIF {
	var seed [8]byte
	n := copy(seed[:], data)
	c := &choices{
		data: data[n:],
		rnd:  rand.New(rand.NewPCG(binary.LittleEndian.Uint64(seed[:]), 0)), //nolint:gosec // Test data has to be reproducible.
	}

	w, h := 1+c.pick(24), 1+c.pick(24)
	paletteSize := []int{2, 3, 16, 255, 256, 256}[c.pick(6)]
	// A narrow range makes colors that are equal or nearly so common.
	colorRange := []int{256, 8}[c.pick(2)]
	newPalette := func() color.Palette {
		pal := make(color.Palette, paletteSize)
		for i := range pal {
			pal[i] = color.RGBA{
				R: uint8(c.rnd.IntN(colorRange)),
				G: uint8(c.rnd.IntN(colorRange)),
				B: uint8(c.rnd.IntN(colorRange)),
				A: 0xFF,
			}
		}
		if c.pick(2) == 0 {
			for range max(paletteSize/4, 1) {
				pal[c.rnd.IntN(paletteSize)] = pal[c.rnd.IntN(paletteSize)]
			}
		}
		if c.pick(3) > 0 {
			pal[c.rnd.IntN(paletteSize)] = color.RGBA{}
		}
		return pal
	}
	shared := newPalette()
	local := c.pick(3) > 0

	g := &gif.GIF{Config: image.Config{Width: w, Height: h}}
	if !local {
		g.Config.ColorModel = shared
	}
	for i := range 1 + c.pick(6) {
		if i > 0 && c.pick(4) == 0 {
			g.Image = append(g.Image, g.Image[c.pick(i)])
		} else {
			pal := shared
			if local && c.pick(3) > 0 {
				pal = newPalette()
			}
			g.Image = append(g.Image, c.frame(w, h, pal))
		}
		g.Delay = append(g.Delay, []int{0, 1, 2, 5, 10, 65535}[c.pick(6)])
		g.Disposal = append(g.Disposal, byte(c.pick(5))) // up to 4, which browsers treat as DisposalPrevious
	}
	return g
}

// frame returns an image somewhere on a w x h screen, filled with noise or one color,
// with some pixels transparent if pal allows it.
func (c *choices) frame(w, h int, pal color.Palette) *image.Paletted {
	r := image.Rect(0, 0, w, h)
	if c.pick(3) > 0 {
		x, y := c.pick(w), c.pick(h)
		r = image.Rect(x, y, x+1+c.pick(w-x), y+1+c.pick(h-y))
	}
	transparent := -1
	for i, col := range pal {
		if _, _, _, a := col.RGBA(); a == 0 {
			transparent = i
			break
		}
	}
	noise := c.pick(2) == 0
	holes := []int{0, 1, 3}[c.pick(3)] // how many pixels in 4 are transparent

	im := filled(r, pal, byte(c.rnd.IntN(len(pal))))
	for i := range im.Pix {
		switch {
		case transparent >= 0 && c.rnd.IntN(4) < holes:
			im.Pix[i] = byte(transparent)
		case noise:
			im.Pix[i] = byte(c.rnd.IntN(len(pal)))
		}
	}
	return im
}
