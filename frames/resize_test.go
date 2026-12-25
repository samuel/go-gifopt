package frames

import (
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"reflect"
	"slices"
	"testing"

	"samuelks.com/gifopt/internal/gifcanvas"
	"samuelks.com/gifopt/internal/giftest"
)

// checkCropped checks that g, once cropped to r, shows that part of what before does.
func checkCropped(t *testing.T, before, g *gif.GIF, r image.Rectangle) {
	t.Helper()
	w, h := gifcanvas.Size(before)
	r = r.Intersect(image.Rect(0, 0, w, h))
	if err := Crop(g, r); err != nil {
		t.Fatal(err)
	}
	if w, h := gifcanvas.Size(g); w != r.Dx() || h != r.Dy() || g.Config.Width != w || g.Config.Height != h {
		t.Errorf("the screen is %dx%d, want %v", w, h, r.Size())
	}
	if !slices.Equal(g.Delay, before.Delay) {
		t.Errorf("delays %v, want %v", g.Delay, before.Delay)
	}
	want, got := gifcanvas.RenderFrames(before), gifcanvas.RenderFrames(g)
	if len(got) != len(want) {
		t.Fatalf("%d frames, want %d", len(got), len(want))
	}
	for i := range got {
		if g.Image[i].Rect.Empty() {
			t.Errorf("frame %d is empty", i)
		}
		for y := range r.Dy() {
			for x := range r.Dx() {
				if c, w := got[i].RGBAAt(x, y), want[i].RGBAAt(r.Min.X+x, r.Min.Y+y); c != w {
					t.Fatalf("frame %d has %v at %d,%d, want %v", i, c, x, y, w)
				}
			}
		}
	}
}

func TestCrop(t *testing.T) {
	for _, f := range giftest.Fixtures() {
		t.Run(f.Name, func(t *testing.T) {
			w, h := gifcanvas.Size(f.GIF())
			for _, r := range []image.Rectangle{
				image.Rect(0, 0, w, h),
				image.Rect(w/2, 0, w, h),
				image.Rect(0, h/3, max(w/2, 1), h),
				image.Rect(w-1, h-1, w, h),
			} {
				checkCropped(t, f.GIF(), f.GIF(), r)
			}
		})
	}
	for seed := range uint64(3000) {
		data := giftest.RandomInput(seed)
		w, h := gifcanvas.Size(giftest.Random(data))
		x, y := int(seed)%w, int(seed/3)%h
		checkCropped(t, giftest.Random(data), giftest.Random(data), image.Rect(x, y, x+1+int(seed%7), y+1+int(seed%5)))
		if t.Failed() {
			t.Fatalf("seed %d", seed)
		}
	}
}

func TestCropCutsToScreen(t *testing.T) {
	const name = "full-frames-opaque"
	g := giftest.ByName(name)
	w, h := g.Config.Width, g.Config.Height
	if err := Crop(g, image.Rect(3, -5, 1000, 4)); err != nil {
		t.Fatal(err)
	}
	if g.Config.Width != w-3 || g.Config.Height != 4 {
		t.Errorf("the screen is %dx%d, want %dx4", g.Config.Width, g.Config.Height, w-3)
	}
	for _, r := range []image.Rectangle{{}, image.Rect(w, 0, w+5, h), image.Rect(-5, 0, 0, h)} {
		g := giftest.ByName(name)
		if err := Crop(g, r); err == nil {
			t.Errorf("%v was accepted", r)
		}
		if !reflect.DeepEqual(g, giftest.ByName(name)) {
			t.Errorf("%v: the GIF was changed", r)
		}
	}
	if err := Crop(&gif.GIF{}, image.Rect(0, 0, 1, 1)); err == nil {
		t.Error("a GIF without images was accepted")
	}
}

// The one pixel that stands for a frame outside the crop must not clear anything, even if that
// frame has no room for a transparent color.
func TestCropHiddenFrame(t *testing.T) {
	build := func() *gif.GIF {
		return &gif.GIF{
			Image: []*image.Paletted{
				image.NewPaletted(image.Rect(0, 0, 8, 8), grays(40, 2)),
				image.NewPaletted(image.Rect(0, 0, 2, 2), grays(0, maxColors)),
				image.NewPaletted(image.Rect(6, 6, 8, 8), grays(90, 2)),
			},
			Delay:    []int{5, 6, 7},
			Disposal: []byte{gif.DisposalNone, gif.DisposalBackground, gif.DisposalNone},
			Config:   image.Config{Width: 8, Height: 8},
		}
	}
	checkCropped(t, build(), build(), image.Rect(4, 4, 8, 8))
}

func TestFitSize(t *testing.T) {
	for _, tc := range []struct{ w, h, maxW, maxH, wantW, wantH int }{
		{500, 300, 0, 0, 500, 300},
		{500, 300, 500, 300, 500, 300},
		{500, 300, 900, 0, 500, 300},
		{500, 300, 250, 0, 250, 150},
		{500, 300, 0, 100, 167, 100},
		{500, 300, 250, 100, 167, 100},
		{500, 300, 100, 250, 100, 60},
		{500, 3, 10, 0, 10, 1},
		{3, 500, 0, 10, 1, 10},
		{65535, 65535, 1, 65534, 1, 1},
		{0, 500, 0, 10, 1, 10},
		{0, 0, 10, 10, 0, 0},
	} {
		got := fitSize(image.Pt(tc.w, tc.h), tc.maxW, tc.maxH)
		if want := image.Pt(tc.wantW, tc.wantH); got != want {
			t.Errorf("%dx%d to fit %dx%d is %v, want %v", tc.w, tc.h, tc.maxW, tc.maxH, got, want)
		}
	}
}

// average returns what a pixel of a canvas scaled from size to newSize has to be. It magnifies both
// to a common size and visits every pixel of that.
func average(c *gifcanvas.Canvas, size, newSize image.Point, x, y int) color.RGBA {
	var r, g, b, n int
	for fy := y * size.Y; fy < (y+1)*size.Y; fy++ {
		for fx := x * size.X; fx < (x+1)*size.X; fx++ {
			if v := c.RGBAAt(fx/newSize.X, fy/newSize.Y); v.A != 0 {
				r, g, b, n = r+int(v.R), g+int(v.G), b+int(v.B), n+1
			}
		}
	}
	if n*2 < size.X*size.Y {
		return color.RGBA{}
	}
	mean := func(sum int) uint8 { return uint8((sum + n/2) / n) }
	return color.RGBA{mean(r), mean(g), mean(b), 255}
}

// checkDownscaled checks that every frame of g, once scaled down, shows the averages of what the
// same frame of before does, with at most a consistent replacement of colors.
func checkDownscaled(t *testing.T, before, g *gif.GIF, maxWidth, maxHeight int) {
	t.Helper()
	if err := Downscale(t.Context(), g, maxWidth, maxHeight); err != nil {
		t.Fatal(err)
	}
	var size image.Point
	size.X, size.Y = gifcanvas.Size(before)
	newSize := fitSize(size, maxWidth, maxHeight)
	if w, h := gifcanvas.Size(g); image.Pt(w, h) != newSize || g.Config.Width != w || g.Config.Height != h {
		t.Fatalf("the screen is %dx%d, want %v", w, h, newSize)
	}
	if !slices.Equal(g.Delay, before.Delay) {
		t.Errorf("delays %v, want %v", g.Delay, before.Delay)
	}

	want, got := gifcanvas.RenderFrames(before), gifcanvas.RenderFrames(g)
	drawn := map[color.RGBA]color.RGBA{}
	exact := true
	inputColors := map[color.RGBA]bool{}
	for i := range got {
		if n := len(g.Image[i].Palette); n > maxColors {
			t.Errorf("frame %d has %d colors", i, n)
		}
		for p := want[i].Pix; len(p) > 0; p = p[4:] {
			inputColors[color.RGBA{p[0], p[1], p[2], p[3]}] = true
		}
		for y := range newSize.Y {
			for x := range newSize.X {
				w := average(want[i], size, newSize, x, y)
				c := got[i].RGBAAt(x, y)
				if c.A != w.A {
					t.Fatalf("frame %d has %v at %d,%d, want %v", i, c, x, y, w)
				}
				if d, ok := drawn[w]; ok && d != c {
					t.Fatalf("frame %d draws %v as %v at %d,%d, and as %v before", i, w, c, x, y, d)
				}
				drawn[w] = c
				exact = exact && c == w
			}
		}
	}
	delete(drawn, color.RGBA{})
	delete(inputColors, color.RGBA{})
	limit := min(max(len(inputColors), minScaledColors), maxColors-1)
	if !exact && len(drawn) <= limit && newSize != size {
		t.Errorf("colors changed, though there are only %d", len(drawn))
	}
	shown := map[color.RGBA]bool{}
	for _, c := range drawn {
		shown[c] = true
	}
	if len(shown) > limit && newSize != size {
		t.Errorf("%d colors, want at most %d", len(shown), limit)
	}
}

func TestDownscale(t *testing.T) {
	for _, f := range giftest.Fixtures() {
		t.Run(f.Name, func(t *testing.T) {
			for _, limit := range []image.Point{{}, {X: 1}, {X: 7}, {Y: 5}, {X: 11, Y: 11}} {
				checkDownscaled(t, f.GIF(), f.GIF(), limit.X, limit.Y)
			}
		})
	}
	runs := uint64(2000)
	if testing.Short() {
		runs = 300
	}
	for seed := range runs {
		data := giftest.RandomInput(seed)
		checkDownscaled(t, giftest.Random(data), giftest.Random(data), 1+int(seed%23), int(seed%19))
		if t.Failed() {
			t.Fatalf("seed %d", seed)
		}
	}
}

// A screen this large could not be rendered whole.
func TestDownscaleHugeScreen(t *testing.T) {
	g := &gif.GIF{
		Image:  []*image.Paletted{image.NewPaletted(image.Rect(60000, 60000, 60040, 60040), grays(50, 2))},
		Delay:  []int{5},
		Config: image.Config{Width: 65535, Height: 65535},
	}
	if err := Downscale(t.Context(), g, 6553, 0); err != nil {
		t.Fatal(err)
	}
	if g.Config.Width != 6553 || g.Config.Height != 6553 {
		t.Errorf("the screen is %dx%d", g.Config.Width, g.Config.Height)
	}
	if r := g.Image[0].Rect; !r.In(image.Rect(5999, 5999, 6005, 6005)) || r.Dx() < 4 {
		t.Errorf("the frame is at %v", r)
	}
}

func TestDownscaleOneFrame(t *testing.T) {
	g := giftest.Noise()
	if err := Downscale(t.Context(), g, 60, 0); err != nil {
		t.Fatal(err)
	}
	if findTransparentColor(g.Image[0].Palette) >= 0 {
		t.Error("an opaque image got a transparent color")
	}
	before := giftest.Noise()
	if err := Reference(t.Context(), before, Config{LossyMaxWidth: 60, LossyMaxColors: 16}); err != nil {
		t.Fatal(err)
	}
	if err := Optimize(t.Context(), before, Config{}); err != nil {
		t.Fatal(err)
	}
	if n := len(before.Image[0].Palette); n > 16 {
		t.Errorf("%d colors, want at most 16", n)
	}
}

func TestResizeRejects(t *testing.T) {
	const name = "full-frames-opaque"
	for _, cfg := range []Config{
		{LossyMaxWidth: -1},
		{LossyMaxHeight: -1},
		{LossyCrop: image.Rectangle{Min: image.Pt(5, 5), Max: image.Pt(5, 9)}},
		{LossyCrop: image.Rect(5000, 0, 5001, 1)},
	} {
		g := giftest.ByName(name)
		if err := Optimize(t.Context(), g, cfg); err == nil {
			t.Errorf("Optimize accepted %+v", cfg)
		}
		if !reflect.DeepEqual(g, giftest.ByName(name)) {
			t.Errorf("%+v: the GIF was changed", cfg)
		}
	}
	if err := Downscale(t.Context(), giftest.ByName(name), -1, 0); err == nil {
		t.Error("a negative width was accepted")
	}
	if err := Downscale(t.Context(), &gif.GIF{}, 1, 1); err == nil {
		t.Error("a GIF without images was accepted")
	}
}

func TestDownscaleCanceled(t *testing.T) {
	const name = "full-frames-opaque"
	for n := 0; ; n++ {
		g := giftest.ByName(name)
		err := Downscale(giftest.CancelAfter(n), g, 7, 0)
		if err == nil {
			if want := 3 * len(giftest.ByName(name).Image); n < want {
				t.Errorf("%d checks, want at least %d", n, want)
			}
			return
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(g, giftest.ByName(name)) {
			t.Fatalf("stopped at check %d: the GIF was changed", n)
		}
	}
}
