// Package giftest provides synthetic GIF fixtures for tests.
//
// They are tiny and generated in process rather than committed as files: they target
// structural cases the real-world corpus in frames/testdata/ does not cover, and they
// keep the suite fast enough to run the whole config matrix against every one.
package giftest

import (
	"image"
	"image/color"
	"image/gif"
	"math/rand/v2"
)

// Fixture is a named synthetic GIF together with the case it exercises.
type Fixture struct {
	// Name identifies the fixture in test output.
	Name string
	// Why describes the structural case the fixture covers.
	Why string
	// GIF builds a fresh GIF. Optimize works in place, so every call must return new
	// images.
	GIF func() *gif.GIF
	// Unencodable marks a GIF that is valid input to Optimize but that no encoder
	// accepts as it is.
	Unencodable bool
}

const (
	fw = 16 // fixture canvas width
	fh = 12 // fixture canvas height
)

// basePalette returns a small opaque palette with a transparent entry last.
func basePalette() color.Palette {
	return color.Palette{
		color.RGBA{R: 0x20, G: 0x20, B: 0x20, A: 0xFF},
		color.RGBA{R: 0xE0, G: 0x10, B: 0x10, A: 0xFF},
		color.RGBA{R: 0x10, G: 0xE0, B: 0x10, A: 0xFF},
		color.RGBA{R: 0x10, G: 0x10, B: 0xE0, A: 0xFF},
		color.RGBA{},
	}
}

// filled returns a paletted image covering r, every pixel set to idx.
func filled(r image.Rectangle, pal color.Palette, idx byte) *image.Paletted {
	im := image.NewPaletted(r, pal)
	for i := range im.Pix {
		im.Pix[i] = idx
	}
	return im
}

// rectIn draws a solid rectangle of idx into im.
func rectIn(im *image.Paletted, r image.Rectangle, idx byte) {
	r = r.Intersect(im.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			im.Pix[im.PixOffset(x, y)] = idx
		}
	}
}

// animation assembles a GIF from frames, delays and disposal methods.
//
// A nil disposal slice is filled in with DisposalNone, matching what gif.DecodeAll
// produces. Fixtures exercising the nil case set the field back to nil themselves.
func animation(images []*image.Paletted, delays []int, disposal []byte, global color.Palette) *gif.GIF {
	if disposal == nil {
		disposal = make([]byte, len(images))
		for i := range disposal {
			disposal[i] = gif.DisposalNone
		}
	}
	g := &gif.GIF{
		Image:     images,
		Delay:     delays,
		Disposal:  disposal,
		LoopCount: 0,
		Config: image.Config{
			ColorModel: global,
			Width:      fw,
			Height:     fh,
		},
	}
	if global == nil {
		g.Config.ColorModel = nil
	}
	return g
}

// Noise returns a one-frame GIF of random pixels, on which a thorough LZW search
// compresses measurably better than a fast one.
func Noise() *gif.GIF {
	pal := basePalette()
	rnd := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // Test data needs a fixed seed.
	im := image.NewPaletted(image.Rect(0, 0, 128, 128), pal)
	for i := range im.Pix {
		im.Pix[i] = byte(rnd.IntN(4))
	}
	g := animation([]*image.Paletted{im}, []int{0}, nil, pal)
	g.Config.Width, g.Config.Height = 128, 128
	return g
}

// Stripes returns a one-frame, 200 pixels wide GIF that gets larger if it is scaled down a little.
func Stripes() *gif.GIF {
	pal := basePalette()[:2]
	im := image.NewPaletted(image.Rect(0, 0, 200, 200), pal)
	for i := range im.Pix {
		im.Pix[i] = byte(i % 200 / 4 % 2)
	}
	g := animation([]*image.Paletted{im}, []int{0}, nil, pal)
	g.Config.Width, g.Config.Height = 200, 200
	return g
}

// ByName returns the GIF of the fixture with the given name, and panics if there is none.
func ByName(name string) *gif.GIF {
	for _, f := range Fixtures() {
		if f.Name == name {
			return f.GIF()
		}
	}
	panic("giftest: no fixture named " + name)
}

// Fixtures returns every synthetic fixture.
func Fixtures() []Fixture {
	return []Fixture{
		{
			Name: "full-frames-opaque",
			Why:  "full-canvas opaque frames, shared global palette, no transparency",
			GIF: func() *gif.GIF {
				pal := basePalette()
				var ims []*image.Paletted
				for i := range 3 {
					im := filled(image.Rect(0, 0, fw, fh), pal, 0)
					rectIn(im, image.Rect(2+i*3, 2, 6+i*3, 8), byte(1+i))
					ims = append(ims, im)
				}
				return animation(ims, []int{10, 10, 10}, nil, pal)
			},
		},
		{
			Name: "partial-frames-transparency",
			Why:  "sub-rect frames that already use a transparent palette index",
			GIF: func() *gif.GIF {
				pal := basePalette()
				first := filled(image.Rect(0, 0, fw, fh), pal, 0)
				second := filled(image.Rect(4, 3, 12, 9), pal, 4) // all transparent
				rectIn(second, image.Rect(5, 4, 9, 7), 2)
				third := filled(image.Rect(6, 2, 14, 10), pal, 4)
				rectIn(third, image.Rect(7, 3, 11, 8), 3)
				return animation([]*image.Paletted{first, second, third},
					[]int{8, 8, 8}, nil, pal)
			},
		},
		{
			Name: "input-disposal-background",
			Why:  "input frames using DisposalBackground; the canvas has transparent holes punched in it that no later frame repaints",
			GIF: func() *gif.GIF {
				pal := basePalette()
				first := filled(image.Rect(0, 0, fw, fh), pal, 1)
				second := filled(image.Rect(4, 4, 8, 8), pal, 2)
				third := filled(image.Rect(2, 2, 6, 6), pal, 3)
				return animation([]*image.Paletted{first, second, third},
					[]int{10, 10, 10},
					[]byte{gif.DisposalNone, gif.DisposalBackground, gif.DisposalNone},
					pal)
			},
		},
		{
			Name: "input-disposal-previous",
			Why:  "input frames using DisposalPrevious; the canvas is rolled back after a frame",
			GIF: func() *gif.GIF {
				pal := basePalette()
				first := filled(image.Rect(0, 0, fw, fh), pal, 1)
				second := filled(image.Rect(4, 4, 10, 9), pal, 2)
				third := filled(image.Rect(1, 1, 7, 6), pal, 3)
				return animation([]*image.Paletted{first, second, third},
					[]int{10, 10, 10},
					[]byte{gif.DisposalNone, gif.DisposalPrevious, gif.DisposalNone},
					pal)
			},
		},
		{
			Name: "input-disposal-4",
			Why:  "input frames using the undefined disposal method 4, which browsers treat as DisposalPrevious",
			GIF: func() *gif.GIF {
				pal := basePalette()
				first := filled(image.Rect(0, 0, fw, fh), pal, 1)
				second := filled(image.Rect(4, 4, 10, 9), pal, 2)
				third := filled(image.Rect(1, 1, 7, 6), pal, 3)
				return animation([]*image.Paletted{first, second, third},
					[]int{10, 10, 10},
					[]byte{gif.DisposalNone, 4, gif.DisposalNone},
					pal)
			},
		},
		{
			Name: "no-graphic-control",
			Why:  "an opaque frame with no delay or disposal method, which encoders write without a graphic control extension, after one that is cleared",
			GIF: func() *gif.GIF {
				pal := color.Palette{color.Black, color.White, color.RGBA{R: 0xFF, A: 0xFF}, color.RGBA{B: 0xFF, A: 0xFF}}
				first := filled(image.Rect(0, 0, fw, fh), pal, 1)
				second := filled(image.Rect(4, 4, 10, 9), pal, 2)
				third := filled(image.Rect(1, 1, 7, 6), pal, 3)
				fourth := filled(image.Rect(0, 0, 2, 2), pal, 0)
				return animation([]*image.Paletted{first, second, third, fourth},
					[]int{10, 10, 0, 10},
					[]byte{gif.DisposalNone, gif.DisposalBackground, 0, gif.DisposalNone},
					pal)
			},
		},
		{
			Name: "all-frames-identical",
			Why:  "every frame renders the same; the optimizer must collapse to one frame and sum the delays",
			GIF: func() *gif.GIF {
				pal := basePalette()
				var ims []*image.Paletted
				for range 4 {
					im := filled(image.Rect(0, 0, fw, fh), pal, 0)
					rectIn(im, image.Rect(3, 3, 9, 9), 2)
					ims = append(ims, im)
				}
				return animation(ims, []int{5, 5, 5, 5}, nil, pal)
			},
		},
		{
			Name: "single-frame",
			Why:  "one frame only; nothing to diff against",
			GIF: func() *gif.GIF {
				pal := basePalette()
				im := filled(image.Rect(0, 0, fw, fh), pal, 3)
				rectIn(im, image.Rect(4, 4, 10, 8), 1)
				return animation([]*image.Paletted{im}, []int{0}, nil, pal)
			},
		},
		{
			Name: "full-256-palette",
			Why:  "all 256 palette entries used, so no free slot exists for a transparent index",
			GIF: func() *gif.GIF {
				pal := make(color.Palette, 256)
				for i := range pal {
					pal[i] = color.RGBA{R: uint8(i), G: uint8(255 - i), B: uint8(i * 7), A: 0xFF}
				}
				// 16x16 frames so every one of the 256 indices is used.
				const n = 16
				var ims []*image.Paletted
				for f := range 3 {
					im := image.NewPaletted(image.Rect(0, 0, n, n), pal)
					for i := range im.Pix {
						im.Pix[i] = byte((i + f*17) % 256)
					}
					ims = append(ims, im)
				}
				g := animation(ims, []int{10, 10, 10}, nil, pal)
				g.Config.Width, g.Config.Height = n, n
				return g
			},
		},
		{
			Name: "local-palettes",
			Why:  "no global palette; each frame carries its own local color table",
			GIF: func() *gif.GIF {
				var ims []*image.Paletted
				for i := range 3 {
					pal := color.Palette{
						color.RGBA{R: uint8(0x30 + i*0x40), G: 0x20, B: 0x20, A: 0xFF},
						color.RGBA{R: 0x10, G: uint8(0x40 + i*0x30), B: 0x90, A: 0xFF},
						color.RGBA{},
					}
					im := filled(image.Rect(0, 0, fw, fh), pal, 0)
					rectIn(im, image.Rect(1+i*2, 2, 7+i*2, 9), 1)
					ims = append(ims, im)
				}
				return animation(ims, []int{10, 10, 10}, nil, nil)
			},
		},
		{
			Name: "one-frame-with-own-palette",
			Why:  "a full global palette shared by every frame but one, so one frame's local table must not cost every frame its own",
			GIF: func() *gif.GIF {
				const n = 16
				global, local := make(color.Palette, 256), make(color.Palette, 256)
				for i := range global {
					global[i] = color.RGBA{R: uint8(i), A: 0xFF}
					local[i] = color.RGBA{G: uint8(i), B: 1, A: 0xFF}
				}
				var ims []*image.Paletted
				for f := range 8 {
					pal := global
					if f == 4 {
						pal = local
					}
					im := image.NewPaletted(image.Rect(0, 0, n, n), pal)
					for i := range im.Pix {
						im.Pix[i] = byte(i/2 + f*9)
					}
					ims = append(ims, im)
				}
				g := animation(ims, []int{5, 5, 5, 5, 5, 5, 5, 5}, nil, global)
				g.Config.Width, g.Config.Height = n, n
				return g
			},
		},
		{
			Name: "new-colors-per-frame",
			Why:  "more than 256 colors overall and small changes, each in new colors, so most of a frame's palette is not needed once only the change is painted",
			GIF: func() *gif.GIF {
				const n, still, fresh = 32, 200, 16
				var ims []*image.Paletted
				for f := range 8 {
					pal := make(color.Palette, 0, still+fresh)
					for i := range still {
						pal = append(pal, color.RGBA{R: uint8(i), G: uint8(255 - i), A: 0xFF})
					}
					for i := range fresh {
						pal = append(pal, color.RGBA{R: uint8(i), G: uint8(f), B: 0xFF, A: 0xFF})
					}
					im := image.NewPaletted(image.Rect(0, 0, n, n), pal)
					for i := range im.Pix {
						im.Pix[i] = byte(i % still)
					}
					for i := range fresh {
						im.Pix[im.PixOffset(3*f+i%4, 5+i/4)] = byte(still + i)
					}
					ims = append(ims, im)
				}
				g := animation(ims, []int{5, 5, 5, 5, 5, 5, 5, 5}, nil, nil)
				g.Config.Width, g.Config.Height = n, n
				return g
			},
		},
		{
			Name: "zero-delays",
			Why:  "every delay is zero, so no state has a nonzero duration",
			GIF: func() *gif.GIF {
				pal := basePalette()
				var ims []*image.Paletted
				for i := range 3 {
					im := filled(image.Rect(0, 0, fw, fh), pal, 0)
					rectIn(im, image.Rect(1+i*4, 1, 5+i*4, 7), 3)
					ims = append(ims, im)
				}
				return animation(ims, []int{0, 0, 0}, nil, pal)
			},
		},
		{
			Name: "nil-disposal-slice",
			Why:  "a hand-built GIF that leaves Disposal nil, as callers constructing frames themselves do",
			GIF: func() *gif.GIF {
				pal := basePalette()
				var ims []*image.Paletted
				for i := range 3 {
					im := filled(image.Rect(0, 0, fw, fh), pal, 0)
					rectIn(im, image.Rect(2, 2+i*2, 10, 6+i*2), 2)
					ims = append(ims, im)
				}
				g := animation(ims, []int{10, 10, 10}, nil, pal)
				g.Disposal = nil
				return g
			},
		},
		{
			Name: "canvas-larger-than-frames",
			Why:  "the logical screen is bigger than any frame, so the uncovered margin must survive optimization",
			GIF: func() *gif.GIF {
				pal := basePalette()
				var ims []*image.Paletted
				for i := range 3 {
					im := filled(image.Rect(0, 0, 8, 6), pal, 0)
					rectIn(im, image.Rect(1+i, 1, 4+i, 4), byte(1+i))
					ims = append(ims, im)
				}
				// Frames cover 8x6 of a 16x12 logical screen.
				return animation(ims, []int{10, 10, 10}, nil, pal)
			},
		},
		{
			Name: "identical-frames-short-delays",
			Why:  "identical frames with delays of 0 and 1, which browsers play as 10, so merging them would play faster",
			GIF: func() *gif.GIF {
				pal := basePalette()
				var ims []*image.Paletted
				for i := range 6 {
					im := filled(image.Rect(0, 0, fw, fh), pal, 0)
					rectIn(im, image.Rect(3, 3, 9, 9), byte(1+i/3))
					ims = append(ims, im)
				}
				return animation(ims, []int{1, 1, 5, 0, 0, 10}, nil, pal)
			},
		},
		{
			Name: "identical-frames-long-delays",
			Why:  "identical frames whose delays add up to more than a frame can store",
			GIF: func() *gif.GIF {
				pal := basePalette()
				var ims []*image.Paletted
				for i := range 3 {
					ims = append(ims, filled(image.Rect(0, 0, fw, fh), pal, byte(i/2)))
				}
				return animation(ims, []int{40000, 40000, 5}, nil, pal)
			},
		},
		{
			Name: "image-used-twice",
			Why:  "a hand-built GIF using one image for two frames, whose pixels must be rewritten only once",
			GIF: func() *gif.GIF {
				pal := basePalette()
				a := filled(image.Rect(0, 0, fw, fh), pal, 2)
				rectIn(a, image.Rect(1, 1, 4, 4), 3)
				b := filled(image.Rect(0, 0, fw, fh), pal, 1)
				return animation([]*image.Paletted{a, b, a}, []int{10, 10, 10}, nil, pal)
			},
		},
		{
			Name: "overlapping-sub-images",
			Why:  "frames cut from one parent image, so they share pixel storage",
			GIF: func() *gif.GIF {
				pal := basePalette()
				parent := filled(image.Rect(0, 0, fw, fh), pal, 2)
				rectIn(parent, image.Rect(4, 4, 9, 8), 3)
				rectIn(parent, image.Rect(8, 2, 12, 6), 1)
				return animation([]*image.Paletted{
					parent,
					parent.SubImage(image.Rect(2, 2, 10, 8)).(*image.Paletted), //nolint:forcetypeassert // SubImage of a Paletted is always a Paletted.
					filled(image.Rect(0, 0, fw, fh), pal, 0),
					parent.SubImage(image.Rect(6, 1, 14, 9)).(*image.Paletted), //nolint:forcetypeassert // SubImage of a Paletted is always a Paletted.
				}, []int{10, 10, 10, 10}, nil, pal)
			},
		},
		{
			Name: "color-missing-under-transparent",
			Why:  "too many colors for one palette, and a frame whose palette lacks the colors showing through its transparent pixels",
			GIF: func() *gif.GIF {
				const n = 16
				pal := make(color.Palette, 256)
				for i := range pal {
					pal[i] = color.RGBA{R: uint8(i), G: uint8(255 - i), B: 0x80, A: 0xFF}
				}
				first := image.NewPaletted(image.Rect(0, 0, n, n), pal)
				for i := range first.Pix {
					first.Pix[i] = byte(i)
				}
				var ims []*image.Paletted
				ims = append(ims, first)
				for f := range 3 {
					own := color.Palette{color.RGBA{B: uint8(f), A: 0xFF}, color.RGBA{}}
					im := filled(image.Rect(0, 0, n, n), own, 1)
					rectIn(im, image.Rect(2+f, 2, 4+f, 4), 0)
					rectIn(im, image.Rect(9, 10+f, 12, 12+f), 0)
					ims = append(ims, im)
				}
				g := animation(ims, []int{10, 10, 10, 10}, nil, nil)
				g.Config.Width, g.Config.Height = n, n
				return g
			},
		},
		{
			Name: "duplicate-before-transparent",
			Why:  "a duplicate color ahead of the transparent entry, too many colors for one palette, and a last frame whose palette lacks colors that a DisposalPrevious brings back, so the frames cannot be rebuilt",
			GIF: func() *gif.GIF {
				const n = 16
				red := color.RGBA{R: 0xFF, A: 0xFF}
				blue := color.RGBA{B: 0xFF, A: 0xFF}
				green := color.RGBA{G: 0xFF, A: 0xFF}

				first := filled(image.Rect(0, 0, n, n), color.Palette{red, red, blue, color.RGBA{}}, 0)
				rectIn(first, image.Rect(2, 2, 6, 6), 2)
				rectIn(first, image.Rect(8, 8, 12, 12), 3)

				pal := make(color.Palette, 256)
				for i := range pal {
					pal[i] = color.RGBA{R: uint8(i), G: uint8(255 - i), B: 0x80, A: 0xFF}
				}
				second := image.NewPaletted(image.Rect(0, 0, n, n), pal)
				for i := range second.Pix {
					second.Pix[i] = byte(i)
				}

				third := filled(image.Rect(0, 0, n, n), color.Palette{green, color.RGBA{}}, 1)
				third.Pix[0], third.Pix[len(third.Pix)-1] = 0, 0

				g := animation([]*image.Paletted{first, second, third}, []int{10, 10, 10},
					[]byte{gif.DisposalNone, gif.DisposalPrevious, gif.DisposalNone}, nil)
				g.Config.Width, g.Config.Height = n, n
				return g
			},
		},
		{
			Name:        "negative-origin",
			Why:         "hand-built frames reaching above and left of the screen, on both axes and on one; the part off screen is never shown",
			Unencodable: true,
			GIF: func() *gif.GIF {
				pal := basePalette()
				first := filled(image.Rect(-3, -2, fw, fh), pal, 0)
				rectIn(first, image.Rect(-3, -2, 4, 3), 1)
				second := filled(image.Rect(-4, -4, 6, 5), pal, 2)
				rectIn(second, image.Rect(-4, -4, 0, 0), 3)
				third := filled(image.Rect(2, -3, 10, 4), pal, 4)
				rectIn(third, image.Rect(3, -3, 8, 2), 3)
				return animation([]*image.Paletted{first, second, third},
					[]int{10, 10, 10}, nil, pal)
			},
		},
		{
			Name:        "negative-origin-single-frame",
			Why:         "a single frame reaching above and left of the screen, which Optimize returns without building deltas",
			Unencodable: true,
			GIF: func() *gif.GIF {
				pal := basePalette()
				im := filled(image.Rect(-3, -2, 10, 8), pal, 0)
				rectIn(im, image.Rect(-3, -2, 5, 4), 2)
				return animation([]*image.Paletted{im}, []int{10}, nil, pal)
			},
		},
		{
			Name:        "frame-entirely-off-screen",
			Why:         "a frame wholly above and left of the screen, which shows nothing",
			Unencodable: true,
			GIF: func() *gif.GIF {
				pal := basePalette()
				first := filled(image.Rect(0, 0, fw, fh), pal, 0)
				hidden := filled(image.Rect(-6, -6, -1, -1), pal, 1)
				third := filled(image.Rect(4, 4, 8, 8), pal, 3)
				return animation([]*image.Paletted{first, hidden, third},
					[]int{10, 10, 10}, nil, pal)
			},
		},
	}
}
