package frames

import (
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"math"
	"reflect"
	"slices"
	"testing"

	"samuelks.com/gifopt/internal/gifcanvas"
	"samuelks.com/gifopt/internal/giftest"
)

func TestDitherColors(t *testing.T) {
	for _, f := range giftest.Fixtures() {
		t.Run(f.Name, func(t *testing.T) {
			for _, n := range []int{2, 3, 4, 7, 64, 256} {
				before, g := f.GIF(), f.GIF()
				if err := DitherColors(t.Context(), g, n); err != nil {
					t.Fatal(err)
				}
				limit := n
				if reservesTransparency(before) {
					limit--
				}
				had, has := shown(before), shown(g)
				if len(has) > limit {
					t.Errorf("%d colors, want at most %d", len(has), limit)
				}
				if len(had) <= limit && !reflect.DeepEqual(g, before) {
					t.Errorf("changed although %d colors fit in %d", len(had), limit)
				}
				if !slices.Equal(g.Delay, before.Delay) || !slices.Equal(g.Disposal, before.Disposal) {
					t.Error("timing or disposal changed")
				}
				if pal, ok := g.Config.ColorModel.(color.Palette); ok && int(g.BackgroundIndex) >= max(len(pal), 1) {
					t.Errorf("background color %d of %d", g.BackgroundIndex, len(pal))
				}

				// A color always becomes the same one at the same place in the pattern, and
				// nothing becomes or stops being transparent.
				type place struct {
					was  color.RGBA
					x, y int
				}
				became := map[place]color.RGBA{}
				a, b := gifcanvas.RenderFrames(before), gifcanvas.RenderFrames(g)
				for i := range a {
					for p := 0; p < len(a[i].Pix); p += 4 {
						x, y := a[i].Pix[p:][:4], b[i].Pix[p:][:4]
						was, is := color.RGBA{x[0], x[1], x[2], x[3]}, color.RGBA{y[0], y[1], y[2], y[3]}
						if was.A != is.A {
							t.Fatalf("frame %d: %v became %v", i, was, is)
						}
						width := a[i].Rect.Dx()
						at := place{was, (p / 4 % width) % ditherSize, (p / 4 / width) % ditherSize}
						if c, ok := became[at]; ok && c != is {
							t.Fatalf("%v became both %v and %v", at, c, is)
						}
						became[at] = is
					}
				}
			}
		})
	}
}

// Averaged over the pattern, a smooth area has to look more like the original than without
// dithering.
func TestDitherColorsGradient(t *testing.T) {
	const size = 128
	gradient := func() *gif.GIF {
		im := image.NewPaletted(image.Rect(0, 0, size, size), grays(0, size))
		for i := range im.Pix {
			im.Pix[i] = uint8(i % size)
		}
		return &gif.GIF{Image: []*image.Paletted{im}, Delay: []int{0}}
	}
	// meanError is how far the average over each square of the pattern is off.
	meanError := func(g *gif.GIF) float64 {
		was, is := gifcanvas.RenderFrames(gradient())[0], gifcanvas.RenderFrames(g)[0]
		total, squares := 0.0, 0
		for y := 0; y < size; y += ditherSize {
			for x := 0; x < size; x += ditherSize {
				diff := 0
				for i := range ditherLevels {
					p := ((y+i/ditherSize)*size + x + i%ditherSize) * 4
					diff += int(is.Pix[p]) - int(was.Pix[p])
				}
				total += math.Abs(float64(diff)) / ditherLevels
				squares++
			}
		}
		return total / float64(squares)
	}

	plain, dithered := gradient(), gradient()
	if err := ReduceColors(t.Context(), plain, 6); err != nil {
		t.Fatal(err)
	}
	if err := DitherColors(t.Context(), dithered, 6); err != nil {
		t.Fatal(err)
	}
	if a, b := meanError(plain), meanError(dithered); b > a*0.6 {
		t.Errorf("off by %.2f with dithering and %.2f without", b, a)
	}
}

// Frames may share their pixels, which must not be dithered twice.
func TestDitherColorsSharedPixels(t *testing.T) {
	im := noise(1, 32, 32, 200, grays(0, 200))
	g := &gif.GIF{Image: []*image.Paletted{im, im}, Delay: []int{5, 5}}
	if err := DitherColors(t.Context(), g, 8); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(g.Image[0].Pix, g.Image[1].Pix) {
		t.Error("the same frame came out differently")
	}
}

func TestMixColors(t *testing.T) {
	grays := [][3]int32{{100, 100, 100}, {116, 116, 116}, {255, 0, 0}}
	for _, tc := range []struct {
		name string
		c    [3]int32
		want mixture
	}{
		{"a chosen color", [3]int32{100, 100, 100}, mixture{0, 0, 0}},
		{"halfway", [3]int32{108, 108, 108}, mixture{0, 1, 8}},
		{"closer to the brighter", [3]int32{111, 111, 111}, mixture{0, 1, 11}},
		{"beyond the last", [3]int32{130, 130, 130}, mixture{1, 1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mixColors(grays, tc.c)
			if got.low == got.high {
				got.share = 0 // It makes no difference then.
			}
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestDitherColorsRejects(t *testing.T) {
	for _, n := range []int{-1, 0, 1, 257} {
		g := giftest.ByName("single-frame")
		if err := DitherColors(t.Context(), g, n); err == nil {
			t.Errorf("%d colors were accepted", n)
		}
		if !reflect.DeepEqual(g, giftest.ByName("single-frame")) {
			t.Error("the GIF was changed")
		}
	}
	if err := DitherColors(t.Context(), &gif.GIF{}, 8); err == nil {
		t.Error("a GIF without images was accepted")
	}
}

func TestDitherColorsCanceled(t *testing.T) {
	for n := 0; ; n++ {
		g := giftest.ByName("full-256-palette")
		err := DitherColors(giftest.CancelAfter(n), g, 8)
		if err == nil {
			if n <= len(g.Image) {
				t.Errorf("only %d checks", n)
			}
			return
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(g, giftest.ByName("full-256-palette")) {
			t.Fatalf("stopped at check %d: the GIF was changed", n)
		}
	}
}
