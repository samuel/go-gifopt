package frames

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"math/rand/v2"
	"testing"

	"samuelks.com/gifopt/gifenc"
	"samuelks.com/gifopt/internal/gifdecode"
	"samuelks.com/gifopt/internal/gifpix"
	"samuelks.com/gifopt/internal/giftest"
)

// strip returns a one-row frame with pal, and a pixel for each of pix.
func strip(pal color.Palette, pix ...byte) *image.Paletted {
	return paletted(image.Rect(0, 0, len(pix), 1), pal, pix...)
}

// grays returns n opaque colors, starting from the given shade.
func grays(from, n int) color.Palette {
	pal := make(color.Palette, n)
	for i := range pal {
		pal[i] = color.RGBA{R: uint8(from + i), G: uint8(from + i), B: uint8(from + i), A: 0xFF}
	}
	return pal
}

// all returns the indices 0 to n-1.
func all(n int) []byte {
	pix := make([]byte, n)
	for i := range pix {
		pix[i] = byte(i)
	}
	return pix
}

// localTables encodes g and returns the size of each frame's local color table, 0 for a
// frame that uses the global one. What it encodes to must have the same pixels as g.
func localTables(t *testing.T, g *gif.GIF) []int {
	t.Helper()
	sizes := make([]int, len(g.Image))
	for i := range g.Image {
		encode := func(global bool) *bytes.Buffer {
			one := &gif.GIF{Image: g.Image[i : i+1], Delay: []int{1}, Config: g.Config}
			if !global {
				one.Config.ColorModel = nil
			}
			var buf bytes.Buffer
			if err := gifenc.EncodeAll(t.Context(), &buf, one, nil); err != nil {
				t.Fatal(err)
			}
			return &buf
		}
		buf := encode(true)
		global := 0
		if pal, ok := g.Config.ColorModel.(color.Palette); ok {
			global = colorTableSize(len(pal))
		}
		if table := colorTableSize(len(g.Image[i].Palette)); buf.Len()-global == encode(false).Len() {
			sizes[i] = table
		}
		out, err := gifdecode.Decode(buf.Bytes(), 0)
		if err != nil {
			t.Fatal(err)
		}
		if !palettedImageEqual(out.Image[0], g.Image[i]) {
			t.Errorf("frame %d does not decode to the same pixels", i)
		}
	}
	return sizes
}

func TestSetColorTables(t *testing.T) {
	none := color.Color(tTransparent)
	with := func(pal color.Palette, i int, c color.Color) color.Palette {
		pal = append(color.Palette(nil), pal...)
		pal[i] = c
		return pal
	}
	many := grays(0, 256)
	for _, tc := range []struct {
		name   string
		images []*image.Paletted
		// global is how many entries the global table has, 0 for none, and local the size
		// in bytes of each frame's own table.
		global int
		local  []int
	}{
		{
			"one palette",
			[]*image.Paletted{strip(color.Palette{tRed, tGreen}, 0, 1), strip(color.Palette{tRed, tGreen}, 1, 0)},
			2,
			[]int{0, 0},
		},
		{
			"single frame with unused colors",
			[]*image.Paletted{strip(many, 7, 90, 200)},
			3,
			[]int{0},
		},
		{
			"the same colors in another order",
			[]*image.Paletted{strip(color.Palette{tRed, tGreen, tBlue}, 0, 1, 2), strip(color.Palette{tBlue, tRed, tGreen}, 0, 1, 2)},
			3,
			[]int{0, 0},
		},
		{
			"different colors that fit in one table",
			[]*image.Paletted{strip(grays(0, 40), all(40)...), strip(grays(50, 40), all(40)...), strip(grays(100, 40), all(40)...)},
			120,
			[]int{0, 0, 0},
		},
		{
			"different colors that take no less in one table",
			[]*image.Paletted{strip(grays(0, 64), all(64)...), strip(grays(100, 64), all(64)...)},
			0,
			[]int{3 * 64, 3 * 64},
		},
		{
			"a different transparent entry in each frame",
			[]*image.Paletted{
				strip(with(many, 3, none), all(256)...),
				strip(with(many, 200, none), all(256)...),
			},
			256,
			[]int{0, 0},
		},
		{
			"every color and transparency",
			[]*image.Paletted{strip(color.Palette{none, tRed, tGreen}, 0, 1, 2), strip(color.Palette{tRed, tGreen}, 0, 1)},
			3,
			[]int{0, 0},
		},
		{
			"one odd frame among many alike",
			[]*image.Paletted{
				strip(grays(0, 100), all(100)...),
				strip(append(append(color.Palette(nil), grays(100, 156)...), color.RGBA{R: 1, A: 0xFF}), all(157)...),
				strip(append(append(color.Palette(nil), grays(100, 156)...), color.RGBA{R: 1, A: 0xFF}), all(157)...),
				strip(append(append(color.Palette(nil), grays(100, 156)...), color.RGBA{R: 1, A: 0xFF}), all(157)...),
			},
			157,
			[]int{3 * 128, 0, 0, 0},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := make([]*image.Paletted, len(tc.images))
			for i, im := range tc.images {
				before[i] = clonePalettedImage(im)
			}
			g := &gif.GIF{Image: tc.images, Config: image.Config{ColorModel: testPalette(), Width: 256, Height: 1}}
			if err := setColorTables(t.Context(), g, Config{}); err != nil {
				t.Fatal(err)
			}
			for i, im := range g.Image {
				if err := gifpix.Validate(im); err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
				if !palettedImageEqual(im, before[i]) {
					t.Errorf("frame %d has other colors than before", i)
				}
			}
			global, _ := g.Config.ColorModel.(color.Palette)
			if len(global) != tc.global {
				t.Errorf("%d global colors, want %d", len(global), tc.global)
			}
			for i, got := range localTables(t, g) {
				if got != tc.local[i] {
					t.Errorf("frame %d: a local table of %d bytes, want %d", i, got, tc.local[i])
				}
			}
		})
	}
}

// A frame of few colors is coded with shorter codes under a small table of its own, which
// can save more than the table takes.
func TestSetColorTablesPrefersANarrowLocalTable(t *testing.T) {
	// One frame of 256 colors, and many of 4, which cannot all have low numbers in the
	// global table.
	const w, h, frames = 40, 40, 21
	rng := rand.New(rand.NewPCG(1, 2))
	var ims []*image.Paletted
	for f := range frames {
		im := image.NewPaletted(image.Rect(0, 0, w, h), grays(0, 256))
		for i := range im.Pix {
			im.Pix[i] = byte(i)
			if f > 0 {
				im.Pix[i] = byte(8*f + rng.IntN(4))
			}
		}
		ims = append(ims, im)
	}
	for _, tc := range []struct {
		cfg  Config
		want int
	}{
		{Config{}, 4},
		// Without comparing sizes, sharing the table is all that counts.
		{Config{DisableFrameCompressibilityCheck: true}, 256},
	} {
		g := &gif.GIF{}
		for _, im := range ims {
			g.Image = append(g.Image, clonePalettedImage(im))
		}
		if err := setColorTables(t.Context(), g, tc.cfg); err != nil {
			t.Fatal(err)
		}
		if got := len(g.Image[frames-1].Palette); got != tc.want {
			t.Errorf("%+v: the last frame's palette has %d colors, want %d", tc.cfg, got, tc.want)
		}
	}
}

func TestSetColorTablesCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pal := grays(0, 256)
	g := &gif.GIF{Image: []*image.Paletted{strip(pal, 9, 8)}}
	if err := setColorTables(ctx, g, Config{}); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled", err)
	}
	if im := g.Image[0]; len(im.Palette) != 256 || !bytes.Equal(im.Pix, []byte{9, 8}) {
		t.Error("the frame was changed")
	}
}

func TestOptimizeDropsUnusedColors(t *testing.T) {
	g := giftest.ByName("new-colors-per-frame")
	if err := Optimize(t.Context(), g, Config{}); err != nil {
		t.Fatal(err)
	}
	if g.Config.ColorModel == nil {
		t.Error("no global color table")
	}
	total := 0
	for i, size := range localTables(t, g) {
		if size > 3*32 {
			t.Errorf("frame %d has a local table of %d bytes, but paints at most 17 colors", i, size)
		}
		total += size
	}
	if total == 0 {
		t.Error("no local tables, though the animation has more colors than one table holds")
	}
}
