package frames

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"math/rand/v2"
	"testing"

	"samuelks.com/gifopt/gifdiff"
	"samuelks.com/gifopt/internal/gifcanvas"
)

// drawLossy runs a lossyMatcher on target over canvas, and returns the pixels painted
// exactly and those the matcher chose.
func drawLossy(t *testing.T, m *lossyMatcher, target, canvas *gifcanvas.Canvas, pal color.Palette, transparent, tol int, skip bool) (painted, out []byte) {
	t.Helper()
	d := &delta{canvas: canvas, canvasDiff: canvasDiff{diff: target.Rect}}
	index := newPaletteIndex(pal, transparent)
	if !d.paint(target, index, tol) {
		t.Fatal("cannot be painted")
	}
	out = make([]byte, len(d.painted))
	m.draw(out, d, index, tol, skip)
	return d.painted, out
}

// noise returns an image of w x h random pixels from the first n colors of pal.
func noise(seed uint64, w, h, n int, pal color.Palette) *image.Paletted {
	rnd := rand.New(rand.NewPCG(seed, 0))
	im := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	for i := range im.Pix {
		im.Pix[i] = byte(rnd.IntN(n))
	}
	return im
}

func TestLossyMatcher(t *testing.T) {
	const w, h = 97, 90 // enough for several dictionary resets
	pal := append(grays(100, 32), color.RGBA{})
	target := canvasOf(w, h, noise(1, w, h, 32, pal))
	canvas := canvasOf(w, h, noise(2, w, h, 32, pal))
	var m lossyMatcher
	var sizer lzwSizer
	previous := compressedSize(t, noise(1, w, h, 32, pal).Pix, 6)

	for _, tol := range []int{0, 2, 6} {
		for _, skip := range []bool{false, true} {
			painted, out := drawLossy(t, &m, target, canvas, pal, 32, tol, skip)
			if tol == 0 && !skip && !bytes.Equal(out, painted) {
				t.Error("pixels changed without a tolerance")
			}
			frame := &image.Paletted{Pix: out, Stride: w, Rect: target.Rect, Palette: pal}
			shown := canvas.Clone()
			shown.Composite(frame)
			if !shown.EqualWithin(target, tol) {
				t.Errorf("tolerance %d: a pixel is off by %d", tol, shown.MaxChannelDiff(target))
			}
			if !skip && bytes.IndexByte(out, 32) >= 0 {
				t.Errorf("tolerance %d: a pixel was skipped", tol)
			}
			if skip || tol == 0 {
				continue
			}
			size, _ := sizer.imageSize(frame, func() int { return 1 << 30 })
			if size >= previous*9/10 {
				t.Errorf("tolerance %d: %d bytes, not much less than %d", tol, size, previous)
			}
			previous = size
		}
	}
}

func TestLossyMatcherCarriesError(t *testing.T) {
	// Without carrying the error, the string for a flat area matches far into a gradient
	// after it, and the pixels there are all too dark.
	const w, h, tol = 64, 40, 12
	pal := grays(100, 64)
	im := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	for i := range im.Pix {
		im.Pix[i] = byte(max(i%w-w/2, 0) / 2)
	}
	target := canvasOf(w, h, im)
	var m lossyMatcher
	painted, out := drawLossy(t, &m, target, gifcanvas.New(w, h), pal, -1, tol, false)
	for y := range h {
		sum, worst := 0, 0
		for i := y * w; i < (y+1)*w; i++ {
			sum += int(painted[i]) - int(out[i])
			worst = max(worst, sum, -sum)
		}
		// Each pixel passes on 3/4 of its error, so a run of errors in one direction
		// soon has to be made up for.
		if worst > 6*tol {
			t.Fatalf("row %d: the error adds up to %d", y, worst)
		}
	}
}

func TestLossyColorTolerance(t *testing.T) {
	size := func(t *testing.T, g *gif.GIF) (n int) {
		t.Helper()
		for _, im := range g.Image {
			n += compressedSize(t, im.Pix, 8)
		}
		return n
	}
	pal := append(grays(100, 32), color.RGBA{})
	const w, h, tol = 60, 50, 5

	for _, tc := range []struct {
		name  string
		build func() *gif.GIF
	}{
		{"one frame", func() *gif.GIF {
			return testGIF([]*image.Paletted{noise(1, w, h, 32, pal)}, []int{0}, w, h)
		}},
		{"many frames", func() *gif.GIF {
			var ims []*image.Paletted
			for i := range uint64(5) {
				ims = append(ims, noise(i, w, h, 32, pal))
			}
			return testGIF(ims, []int{5, 6, 7, 8, 9}, w, h)
		}},
		// The second frame leaves most of the first one, which is no longer quite the right
		// color, and has none of its colors. There are too many for one palette.
		{"a palette without the colors on the canvas", func() *gif.GIF {
			var colors color.Palette
			for i := range 255 {
				colors = append(colors, color.RGBA{R: 200, G: uint8(i % 16), B: uint8(i / 16), A: 0xFF})
			}
			second := noise(2, w, h, 255, append(colors, color.RGBA{}))
			for i := range second.Pix {
				if i%w >= 20 && i != len(second.Pix)-1 {
					second.Pix[i] = 255
				}
			}
			return testGIF([]*image.Paletted{noise(1, w, h, 32, pal), second}, []int{5, 6}, w, h)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reference, exact, lossy := tc.build(), tc.build(), tc.build()
			if err := Optimize(t.Context(), exact, Config{}); err != nil {
				t.Fatal(err)
			}
			if err := Optimize(t.Context(), lossy, Config{LossyColorTolerance: tol}); err != nil {
				t.Fatal(err)
			}
			res := gifdiff.Compare(reference, lossy)
			if beyond := res.Beyond(tol); beyond.HasVisualDiff() {
				t.Errorf("beyond the tolerance: %v", beyond.VisualMessages())
			}
			if a, b := size(t, exact), size(t, lossy); b > a*8/10 {
				t.Errorf("%d bytes, not much less than %d without the tolerance", b, a)
			}
		})
	}
}

func TestDiffCanvasTolerance(t *testing.T) {
	pal := append(grays(100, 32), color.RGBA{})
	r := image.Rect(0, 0, 5, 1)
	target := canvasOf(5, 1, paletted(r, pal, 4, 1, 9, 5, 32))
	canvas := canvasOf(5, 1, paletted(r, pal, 0, 1, 1, 1, 1))
	d := diffCanvas(target, canvas, 4)
	if want := image.Rect(2, 0, 5, 1); d.diff != want {
		t.Errorf("diff: got %v, want %v", d.diff, want)
	}
	if want := image.Rect(4, 0, 5, 1); d.erase != want {
		t.Errorf("erase: got %v, want %v", d.erase, want)
	}
}
