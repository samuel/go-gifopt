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

	"samuelks.com/gifopt/gifdiff"
	"samuelks.com/gifopt/internal/gifcanvas"
	"samuelks.com/gifopt/internal/giftest"
)

// grayFrames returns an animation of one-pixel frames, one for each delay, that all look
// different. Where same is set, the frame looks like the one before.
func grayFrames(delays []int, same ...int) *gif.GIF {
	g := &gif.GIF{Delay: delays, Config: image.Config{Width: 1, Height: 1}}
	pal := grays(0, 100)
	var v byte
	for i := range delays {
		if !slices.Contains(same, i) {
			v++
		}
		im := image.NewPaletted(image.Rect(0, 0, 1, 1), pal)
		im.Pix[0] = v
		g.Image = append(g.Image, im)
	}
	return g
}

func TestDropFramesChoice(t *testing.T) {
	for _, tc := range []struct {
		name string
		g    *gif.GIF
		n    int
		// want has the gray level and delay of each frame that is left.
		want [][2]int
	}{
		{"every second", grayFrames([]int{5, 5, 5, 5, 5}), 2, [][2]int{{1, 10}, {3, 10}, {5, 5}}},
		{"every third", grayFrames([]int{5, 6, 7, 5, 5, 5, 5}), 3, [][2]int{{1, 11}, {3, 7}, {4, 5}, {5, 10}, {7, 5}}},
		{"first stays", grayFrames([]int{2, 50}), 2, [][2]int{{1, 52}}},
		{"pause stays", grayFrames([]int{5, 5, 5, 90, 5, 5}), 2, [][2]int{{1, 15}, {4, 90}, {5, 10}}},
		{"too few", grayFrames([]int{5, 5}), 3, [][2]int{{1, 5}, {2, 5}}},
		{"browser delays", grayFrames([]int{0, 1, 4, 1}), 2, [][2]int{{1, 24}, {4, 1}}},
		{"repeated frames", grayFrames([]int{5, 5, 5, 5, 5}, 1, 3), 2, [][2]int{{1, 5}, {1, 15}, {3, 5}}},
		{"long delays", grayFrames([]int{65000, 65000}), 2, [][2]int{{1, 65000}, {1, 65000}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := DropFrames(t.Context(), tc.g, tc.n); err != nil {
				t.Fatal(err)
			}
			levels := grays(0, 100)
			var got [][2]int
			for i, c := range gifcanvas.RenderFrames(tc.g) {
				got = append(got, [2]int{slices.Index(levels, color.Color(c.RGBAAt(0, 0))), tc.g.Delay[i]})
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// What is left has to look like it did, and appear and disappear when it did.
func checkDropped(t *testing.T, before, g *gif.GIF, n int) {
	t.Helper()
	if err := DropFrames(t.Context(), g, n); err != nil {
		t.Fatal(err)
	}
	a, b := gifdiff.Render(before), gifdiff.Render(g)
	start := func(states []gifdiff.State) (times []int, total int) {
		for _, s := range states {
			times = append(times, total)
			total += s.BrowserDelay
		}
		return times, total
	}
	timesA, totalA := start(a)
	timesB, totalB := start(b)
	if totalA != totalB {
		t.Errorf("plays for %d, want %d", totalB, totalA)
	}
	for i, s := range b {
		j, ok := slices.BinarySearch(timesA, timesB[i])
		if !ok || !slices.Equal(a[j].Canvas.Pix, s.Canvas.Pix) {
			t.Fatalf("state %d is not what the input shows at %d", i, timesB[i])
		}
	}
	// Two states that become neighbors can look the same, so there can be fewer.
	if want := len(a) - len(a)/n; len(b) > want {
		t.Errorf("%d states left of %d, want at most %d", len(b), len(a), want)
	}
	for i, im := range g.Image {
		if len(im.Palette) > maxColors {
			t.Errorf("frame %d has %d colors", i, len(im.Palette))
		}
	}
}

func TestDropFrames(t *testing.T) {
	for _, f := range giftest.Fixtures() {
		t.Run(f.Name, func(t *testing.T) {
			for _, n := range []int{2, 3, 5} {
				checkDropped(t, f.GIF(), f.GIF(), n)
			}
		})
	}
	for seed := range uint64(3000) {
		data := giftest.RandomInput(seed)
		checkDropped(t, giftest.Random(data), giftest.Random(data), 2+int(seed%3))
		if t.Failed() {
			t.Fatalf("seed %d", seed)
		}
	}
}

// The third frame has to draw its own 200 colors and the 200 of the dropped frame. Later
// frames must not try to correct the colors that changed.
func TestDropFramesTooManyColors(t *testing.T) {
	build := func() *gif.GIF {
		g := &gif.GIF{Delay: []int{5, 5, 5, 5}, Config: image.Config{Width: 40, Height: 40}}
		add := func(r image.Rectangle, pal color.Palette) {
			im := image.NewPaletted(r, pal)
			for i := range im.Pix {
				im.Pix[i] = byte(i % len(pal))
			}
			g.Image = append(g.Image, im)
		}
		reds := make(color.Palette, 200)
		for i := range reds {
			reds[i] = color.RGBA{uint8(i), 0, 0, 255}
		}
		add(image.Rect(0, 0, 40, 40), color.Palette{color.RGBA{0, 0, 255, 255}})
		add(image.Rect(0, 0, 40, 20), reds)
		add(image.Rect(0, 20, 40, 40), grays(20, 200))
		add(image.Rect(0, 0, 1, 1), color.Palette{color.RGBA{0, 255, 0, 255}})
		return g
	}
	g := build()
	// The groups are frames 1 to 3, of which the third goes unless the second is shorter.
	g.Delay[1] = 4
	if err := DropFrames(t.Context(), g, 3); err != nil {
		t.Fatal(err)
	}
	if len(g.Image) != 3 {
		t.Fatalf("%d frames, want 3", len(g.Image))
	}
	if n := len(g.Image[1].Palette); n > maxColors {
		t.Errorf("%d colors", n)
	}
	want, got := gifcanvas.RenderFrames(build()), gifcanvas.RenderFrames(g)
	if worst := got[1].MaxChannelDiff(want[2]); worst == 0 || worst > 4 {
		t.Errorf("colors are off by up to %d", worst)
	}
	if r := g.Image[2].Rect; r != image.Rect(0, 0, 1, 1) {
		t.Errorf("the last frame draws %v again", r)
	}
}

func TestDropFramesRejects(t *testing.T) {
	const name = "full-frames-opaque"
	for _, n := range []int{-1, 0, 1} {
		if err := DropFrames(t.Context(), giftest.ByName(name), n); err == nil {
			t.Errorf("%d was accepted", n)
		}
		if n == 0 {
			continue
		}
		g := giftest.ByName(name)
		if err := Optimize(t.Context(), g, Config{LossyDropFrames: n}); err == nil {
			t.Errorf("Optimize accepted %d", n)
		}
		if !reflect.DeepEqual(g, giftest.ByName(name)) {
			t.Error("the GIF was changed")
		}
	}
	if err := DropFrames(t.Context(), &gif.GIF{}, 2); err == nil {
		t.Error("a GIF without images was accepted")
	}
}

func TestDropFramesCanceled(t *testing.T) {
	const name = "full-frames-opaque"
	for n := 0; ; n++ {
		g := giftest.ByName(name)
		err := DropFrames(giftest.CancelAfter(n), g, 2)
		if err == nil {
			if want := 2 * len(giftest.ByName(name).Image); n < want {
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

// What the dropped frame would have cleared reaches past the frame before it, which has to grow
// but uses all 256 colors.
func TestDropFramesGrowsFullPalette(t *testing.T) {
	full := grays(0, maxColors)
	for i := range full {
		full[i] = color.RGBA{uint8(i), 0, 0, 255}
	}
	image1 := image.NewPaletted(image.Rect(0, 0, 32, 16), full)
	for i := range image1.Pix {
		image1.Pix[i] = byte(i)
	}
	blue := color.Palette{color.RGBA{0, 0, 255, 255}}
	build := func() *gif.GIF {
		return &gif.GIF{
			Image: []*image.Paletted{
				image.NewPaletted(image.Rect(0, 0, 32, 32), blue),
				clonePalettedImage(image1),
				image.NewPaletted(image.Rect(0, 8, 32, 32), blue),
				image.NewPaletted(image.Rect(0, 0, 1, 1), blue),
			},
			Delay:    []int{5, 5, 2, 5},
			Disposal: []byte{gif.DisposalNone, gif.DisposalNone, gif.DisposalBackground, gif.DisposalNone},
			Config:   image.Config{Width: 32, Height: 32},
		}
	}
	before, g := build(), build()
	second := g.Image[1]
	if err := DropFrames(t.Context(), g, 4); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(second, image1) {
		t.Error("the input image was changed")
	}
	want, got := gifcanvas.RenderFrames(before), gifcanvas.RenderFrames(g)
	if len(got) != 3 {
		t.Fatalf("%d frames, want 3", len(got))
	}
	if worst := got[1].MaxChannelDiff(want[1]); worst > 1 {
		t.Errorf("the grown frame is off by %d", worst)
	}
	if n := got[1].CountDiff(want[1]); n > 2 {
		t.Errorf("%d pixels of the grown frame changed, want at most the 2 of one color", n)
	}
	// It has to draw 256 colors again, over a cleared canvas.
	if worst := got[2].MaxChannelDiff(want[3]); worst > 1 {
		t.Errorf("the last frame is off by %d", worst)
	}
}
