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

// shown returns the colors g shows, without transparency.
func shown(g *gif.GIF) map[color.RGBA]bool {
	colors := map[color.RGBA]bool{}
	for _, c := range gifcanvas.RenderFrames(g) {
		for i := 0; i < len(c.Pix); i += 4 {
			if c.Pix[i+3] != 0 {
				colors[color.RGBA{c.Pix[i], c.Pix[i+1], c.Pix[i+2], c.Pix[i+3]}] = true
			}
		}
	}
	return colors
}

func TestReduceColors(t *testing.T) {
	for _, f := range giftest.Fixtures() {
		t.Run(f.Name, func(t *testing.T) {
			for _, n := range []int{2, 3, 4, 7, 64, 256} {
				before, g := f.GIF(), f.GIF()
				if err := ReduceColors(t.Context(), g, n); err != nil {
					t.Fatal(err)
				}
				limit := n
				if len(g.Image) > 1 || usesTransparency(g.Image) {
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

				// Every color becomes one other color, the closest, and nothing becomes or
				// stops being transparent.
				a, b := gifcanvas.RenderFrames(before), gifcanvas.RenderFrames(g)
				became := map[color.RGBA]color.RGBA{}
				for i := range a {
					for p := 0; p < len(a[i].Pix); p += 4 {
						x, y := a[i].Pix[p:][:4], b[i].Pix[p:][:4]
						was, is := color.RGBA{x[0], x[1], x[2], x[3]}, color.RGBA{y[0], y[1], y[2], y[3]}
						if was.A != is.A {
							t.Fatalf("frame %d: %v became %v", i, was, is)
						}
						if c, ok := became[was]; ok && c != is {
							t.Fatalf("%v became both %v and %v", was, c, is)
						}
						became[was] = is
					}
				}
				for was, is := range became {
					for other := range has {
						if was.A != 0 && distance(was, other) < distance(was, is) {
							t.Errorf("%v became %v, but %v is closer", was, is, other)
						}
					}
				}

				again := reflect.ValueOf(shown(g)).Len()
				palettes := make([]color.Palette, len(g.Image))
				for i, im := range g.Image {
					palettes[i] = im.Palette
				}
				if err := ReduceColors(t.Context(), g, n); err != nil {
					t.Fatal(err)
				}
				for i, im := range g.Image {
					if !paletteEqual(im.Palette, palettes[i]) || again != len(shown(g)) {
						t.Fatal("a second call changed it")
					}
				}
			}
		})
	}
}

func distance(a, b color.RGBA) float64 {
	return math.Hypot(math.Hypot(float64(a.R)-float64(b.R), float64(a.G)-float64(b.G)), float64(a.B)-float64(b.B))
}

// A few pixels of a color unlike any other must not lose it to shades of the background.
func TestReduceColorsKeepsDetails(t *testing.T) {
	pal := append(grays(0, 200), color.RGBA{255, 0, 0, 255})
	im := noise(1, 200, 200, 200, pal)
	for i := range 3 {
		im.Pix[1000+i] = 200
	}
	g := &gif.GIF{Image: []*image.Paletted{im}, Delay: []int{0}}
	if err := ReduceColors(t.Context(), g, 16); err != nil {
		t.Fatal(err)
	}
	if got := color.RGBAModel.Convert(g.Image[0].At(1000%200, 1000/200)); got != (color.RGBA{255, 0, 0, 255}) {
		t.Errorf("red became %v", got)
	}
	if got := len(shown(g)); got != 16 {
		t.Errorf("%d colors, want 16", got)
	}
}

func TestReduceColorsRejects(t *testing.T) {
	for _, n := range []int{-1, 0, 1, 257} {
		if err := ReduceColors(t.Context(), giftest.ByName("single-frame"), n); err == nil {
			t.Errorf("%d colors were accepted", n)
		}
		if n == 0 {
			continue
		}
		g := giftest.ByName("single-frame")
		if err := Optimize(t.Context(), g, Config{LossyMaxColors: n}); err == nil {
			t.Errorf("Optimize accepted %d colors", n)
		}
		if !reflect.DeepEqual(g, giftest.ByName("single-frame")) {
			t.Error("the GIF was changed")
		}
	}
	if err := ReduceColors(t.Context(), &gif.GIF{}, 8); err == nil {
		t.Error("a GIF without images was accepted")
	}
}

func TestReduceColorsCanceled(t *testing.T) {
	for n := 0; ; n++ {
		g := giftest.ByName("full-256-palette")
		err := ReduceColors(giftest.CancelAfter(n), g, 8)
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

// Every color table has to fit the limit, transparent entry included.
func TestOptimizeMaxColorsTableSize(t *testing.T) {
	for _, f := range giftest.Fixtures() {
		for _, cfg := range []Config{{LossyMaxColors: 4}, {LossyMaxColors: 8, LossyColorTolerance: 5}, {LossyMaxColors: 4, LossyDither: true}} {
			g := f.GIF()
			if err := Optimize(t.Context(), g, cfg); err != nil {
				t.Fatal(err)
			}
			global, _ := g.Config.ColorModel.(color.Palette)
			if len(global) > cfg.LossyMaxColors {
				t.Errorf("%s: %d entries in the global table, want at most %d", f.Name, len(global), cfg.LossyMaxColors)
			}
			for i, im := range g.Image {
				if len(im.Palette) > cfg.LossyMaxColors {
					t.Errorf("%s: %d entries for frame %d, want at most %d", f.Name, len(im.Palette), i, cfg.LossyMaxColors)
				}
			}
		}
	}
}
