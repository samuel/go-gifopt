package target

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/gif"
	"os"
	"reflect"
	"testing"

	"samuelks.com/gifopt/frames"
	"samuelks.com/gifopt/gifenc"
	"samuelks.com/gifopt/internal/gifdecode"
	"samuelks.com/gifopt/internal/giftest"
)

// load returns a 160x120 animation with many colors.
func load(t *testing.T) *gif.GIF {
	t.Helper()
	data, err := os.ReadFile("../../frames/testdata/R2D2 Burrito.gif")
	if err != nil {
		t.Fatal(err)
	}
	g, err := gifdecode.Decode(data, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := frames.Crop(g, image.Rect(180, 60, 340, 180)); err != nil {
		t.Fatal(err)
	}
	return g
}

func encoded(t *testing.T, g *gif.GIF, cfg frames.Config, enc gifenc.Options) int {
	t.Helper()
	g = clone(g)
	if err := frames.Optimize(t.Context(), g, cfg); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := gifenc.EncodeAll(t.Context(), &buf, g, &enc); err != nil {
		t.Fatal(err)
	}
	return buf.Len()
}

// fastOptions returns encoder options for which estimates are exact.
func fastOptions() gifenc.Options {
	lzw := gifenc.DefaultLZWOptions()
	lzw.AlignmentPositions, lzw.Refine, lzw.NonGreedy, lzw.SmartGreedy = 16, false, false, false
	return gifenc.Options{LZW: &lzw}
}

func TestSearch(t *testing.T) {
	g := load(t)
	for _, tc := range []struct {
		name   string
		target int
		cfg    frames.Config
		enc    gifenc.Options
		// check reports whether the settings are of the kind expected.
		check func(c frames.Config) bool
	}{
		{"lossless", 40_000, frames.Config{}, fastOptions(), func(c frames.Config) bool {
			return c == frames.Config{}
		}},
		{"colors", 20_000, frames.Config{}, fastOptions(), func(c frames.Config) bool {
			return c.LossyMaxColors > minColors && c.LossyMaxColors < 256 && c.LossyMaxWidth == 0
		}},
		{"default encoder", 20_000, frames.Config{}, gifenc.Options{}, func(c frames.Config) bool {
			return c.LossyMaxColors > minColors && c.LossyMaxWidth == 0
		}},
		{"width", 7_000, frames.Config{}, fastOptions(), func(c frames.Config) bool {
			return c.LossyMaxColors >= minColors && c.LossyMaxWidth > 16 && c.LossyMaxWidth < 160
		}},
		{"tall", 3_000, frames.Config{LossyCrop: image.Rect(40, 0, 100, 120)}, fastOptions(), func(c frames.Config) bool {
			return c.LossyCrop == image.Rect(40, 0, 100, 120) && c.LossyMaxHeight > 12 && c.LossyMaxHeight < 120 && c.LossyMaxWidth == 0
		}},
		{"other settings stay", 3_000, frames.Config{LossyMaxColors: 20, LossyMaxWidth: 120, LossyDropFrames: 2}, fastOptions(), func(c frames.Config) bool {
			return c.LossyMaxColors == 20 && c.LossyMaxWidth < 120 && c.LossyDropFrames == 2
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := Search(t.Context(), g, tc.target, tc.cfg, tc.enc)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.check(got) {
				t.Errorf("got %+v", got)
			}
			size := encoded(t, g, got, tc.enc)
			if size > tc.target {
				t.Errorf("%d bytes, want at most %d", size, tc.target)
			}
			if got != tc.cfg && size < tc.target*9/10 {
				t.Errorf("only %d bytes of %d used", size, tc.target)
			}
		})
	}
	if !reflect.DeepEqual(g, load(t)) {
		t.Error("the GIF was changed")
	}
}

// With an estimate that is far too low, the result still has to fit.
func TestSearchWrongEstimate(t *testing.T) {
	g := load(t)
	enc := fastOptions()
	enc.LZW.MaxDictionary = 300
	const target = 10_000
	s := &searcher{ctx: t.Context(), g: g, target: target, lzw: *enc.LZW, estimate: *fastOptions().LZW}
	low, err := s.search(frames.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if size := encoded(t, g, low, enc); size <= target {
		t.Fatalf("the estimate is not too low: %d bytes", size)
	}
	got, err := s.checked(frames.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if size := encoded(t, g, got, enc); size > target {
		t.Errorf("%d bytes, want at most %d", size, target)
	}
}

func TestSearchFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		g      *gif.GIF
		target int
		cfg    frames.Config
		want   error // nil for any
	}{
		{"unreachable", giftest.Noise(), 20, frames.Config{}, ErrTargetSize},
		{"one pixel", &gif.GIF{
			Image: []*image.Paletted{giftest.Noise().Image[0].SubImage(image.Rect(0, 0, 1, 1)).(*image.Paletted)},
			Delay: []int{0},
		}, 5, frames.Config{}, ErrTargetSize},
		{"no target", giftest.Noise(), 0, frames.Config{}, nil},
		{"bad setting", giftest.Noise(), 1000, frames.Config{LossyMaxColors: 1}, nil},
		{"nil image", &gif.GIF{Image: []*image.Paletted{nil}, Delay: []int{0}}, 1000, frames.Config{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Search(t.Context(), tc.g, tc.target, tc.cfg, fastOptions())
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Errorf("got %+v, %v", got, err)
			}
			if got != tc.cfg {
				t.Errorf("the settings changed to %+v", got)
			}
		})
	}
}

func TestSearchCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Search(ctx, giftest.Noise(), 1000, frames.Config{}, fastOptions()); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	for _, n := range []int{5, 20, 60} {
		if _, err := Search(giftest.CancelAfter(n), load(t), 7_000, frames.Config{}, fastOptions()); !errors.Is(err, context.Canceled) {
			t.Errorf("after %d checks: got %v", n, err)
		}
	}
}

func TestFits(t *testing.T) {
	for _, tc := range []struct {
		size, target int
		cfg          frames.Config
		want         bool
	}{
		{10, 10, frames.Config{LossyMaxColors: 5}, true},
		{11, 10, frames.Config{}, false},
		{10, 10, frames.Config{LossyMaxWidth: 5}, false},
		{10, 10, frames.Config{LossyMaxHeight: 5}, false},
		{10, 10, frames.Config{LossyCrop: image.Rect(0, 0, 1, 1)}, false},
	} {
		if got := Fits(tc.size, tc.target, tc.cfg); got != tc.want {
			t.Errorf("%+v: got %v", tc, got)
		}
	}
}
