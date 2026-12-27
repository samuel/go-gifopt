package gifopt_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/gif"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"samuelks.com/gifopt"
	"samuelks.com/gifopt/frames"
	"samuelks.com/gifopt/gifdiff"
	"samuelks.com/gifopt/gifenc"
	"samuelks.com/gifopt/internal/gifdecode"
	"samuelks.com/gifopt/internal/giftest"
)

func TestOptimizeIsLossless(t *testing.T) {
	for _, f := range giftest.Fixtures() {
		if f.Unencodable {
			continue
		}
		for level := gifopt.LevelDefault; level <= gifopt.LevelThorough; level++ {
			t.Run(f.Name, func(t *testing.T) {
				var in bytes.Buffer
				if err := gif.EncodeAll(&in, f.GIF()); err != nil {
					t.Fatal(err)
				}
				var out bytes.Buffer
				if err := gifopt.Optimize(t.Context(), &out, bytes.NewReader(in.Bytes()), &gifopt.Options{Level: level}); err != nil {
					t.Fatalf("level %d: %v", level, err)
				}
				got, err := gifdecode.Decode(out.Bytes(), 0)
				if err != nil {
					t.Fatalf("level %d: decoding the result: %v", level, err)
				}
				if res := gifdiff.Compare(f.GIF(), got); res.HasVisualDiff() {
					t.Errorf("level %d changed the animation:\n  %s",
						level, strings.Join(res.VisualMessages(), "\n  "))
				}
			})
		}
	}
}

func TestOptimizeIsTheTwoSteps(t *testing.T) {
	// The default must be exactly frames.Optimize then gifenc.EncodeAll, each with its
	// own defaults, so a caller can switch to the sub-packages without changing the
	// output.
	for _, f := range giftest.Fixtures() {
		t.Run(f.Name, func(t *testing.T) {
			var got bytes.Buffer
			if err := gifopt.OptimizeGIF(t.Context(), &got, f.GIF(), nil); err != nil {
				t.Fatal(err)
			}
			g := f.GIF()
			if err := frames.Optimize(t.Context(), g, frames.Config{}); err != nil {
				t.Fatal(err)
			}
			var want bytes.Buffer
			if err := gifenc.EncodeAll(t.Context(), &want, g, nil); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want.Bytes()) {
				t.Errorf("OptimizeGIF wrote %d bytes, the two steps %d", got.Len(), want.Len())
			}
		})
	}
}

func TestLevels(t *testing.T) {
	lzw := func(t *testing.T, level gifopt.Level) gifenc.LZWOptions {
		t.Helper()
		opts, err := gifopt.Options{Level: level}.EncoderOptions()
		if err != nil {
			t.Fatalf("level %d: %v", level, err)
		}
		return *opts.LZW
	}

	t.Run("levels are lossless", func(t *testing.T) {
		// The lossy settings are never part of a level: choosing how hard to work must
		// not quietly change what the animation looks like.
		for level := gifopt.LevelDefault; level <= gifopt.LevelThorough; level++ {
			if cfg := (gifopt.Options{Level: level}).FramesConfig(); cfg != (frames.Config{}) {
				t.Errorf("level %d changes the frame settings: %+v", level, cfg)
			}
		}
	})

	t.Run("search breadth increases with the level", func(t *testing.T) {
		for level := gifopt.LevelFast; level < gifopt.LevelThorough; level++ {
			a, b := lzw(t, level).AlignmentPositions, lzw(t, level+1).AlignmentPositions
			if a <= 0 {
				t.Fatalf("level %d leaves the search breadth unset", level)
			}
			if a >= b {
				t.Errorf("level %d searches %d positions, not fewer than level %d's %d",
					level, a, level+1, b)
			}
		}
	})

	t.Run("the default is balanced, which is gifenc's default", func(t *testing.T) {
		// DeepEqual rather than ==: LZWOptions carries a Progress func, which makes it
		// uncomparable. Both are nil here, which DeepEqual accepts.
		want := gifenc.DefaultLZWOptions()
		for _, level := range []gifopt.Level{gifopt.LevelDefault, gifopt.LevelBalanced} {
			if got := lzw(t, level); !reflect.DeepEqual(got, want) {
				t.Errorf("level %d:\n got %+v\nwant %+v", level, got, want)
			}
		}
	})

	t.Run("unknown levels are rejected", func(t *testing.T) {
		for _, level := range []gifopt.Level{-1, gifopt.LevelThorough + 1} {
			if _, err := (gifopt.Options{Level: level}).EncoderOptions(); err == nil {
				t.Errorf("level %d was accepted", level)
			}
		}
	})
}

func TestOptimizeNeverGrows(t *testing.T) {
	g := giftest.Noise()
	var in bytes.Buffer
	exhaustive := gifenc.DefaultLZWOptions()
	exhaustive.Alignment = 1
	if err := frames.Optimize(t.Context(), g, frames.Config{}); err != nil {
		t.Fatal(err)
	}
	if err := gifenc.EncodeAll(t.Context(), &in, g, &gifenc.Options{LZW: &exhaustive}); err != nil {
		t.Fatal(err)
	}
	fast := &gifopt.Options{Level: gifopt.LevelFast}

	g, err := gif.DecodeAll(bytes.NewReader(in.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	var reencoded bytes.Buffer
	if err := gifopt.OptimizeGIF(t.Context(), &reencoded, g, fast); err != nil {
		t.Fatal(err)
	}
	if reencoded.Len() <= in.Len() {
		t.Fatalf("fixture is wrong: the fast level writes %d bytes, not more than %d", reencoded.Len(), in.Len())
	}

	var out bytes.Buffer
	if err := gifopt.Optimize(t.Context(), &out, bytes.NewReader(in.Bytes()), fast); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), in.Bytes()) {
		t.Errorf("got %d bytes, want the %d-byte input unchanged", out.Len(), in.Len())
	}
}

// The input can't take the place of a result that has to have another size.
func TestOptimizeResizesEvenIfLarger(t *testing.T) {
	var in bytes.Buffer
	if err := gif.EncodeAll(&in, giftest.Stripes()); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := gifopt.Optimize(t.Context(), &out, bytes.NewReader(in.Bytes()), &gifopt.Options{LossyMaxWidth: 190}); err != nil {
		t.Fatal(err)
	}
	if out.Len() <= in.Len() {
		t.Fatalf("the result has %d bytes and the input %d, so this tests nothing", out.Len(), in.Len())
	}
	cfg, err := gif.DecodeConfig(&out)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Width != 190 || cfg.Height != 190 {
		t.Errorf("the result is %dx%d, want 190x190", cfg.Width, cfg.Height)
	}
}

func TestOptimizeTargetSize(t *testing.T) {
	file, err := os.ReadFile("frames/testdata/R2D2 Burrito.gif")
	if err != nil {
		t.Fatal(err)
	}
	// A part of it is enough, and faster.
	var small bytes.Buffer
	crop := &gifopt.Options{Level: gifopt.LevelFast, LossyCrop: image.Rect(180, 60, 340, 180)}
	if err := gifopt.Optimize(t.Context(), &small, bytes.NewReader(file), crop); err != nil {
		t.Fatal(err)
	}
	data := small.Bytes()
	optimize := func(opts gifopt.Options) ([]byte, error) {
		var out bytes.Buffer
		err := gifopt.Optimize(t.Context(), &out, bytes.NewReader(data), &opts)
		return out.Bytes(), err
	}
	for _, limit := range []int{len(data) * 2 / 3, len(data) / 4} {
		opts := gifopt.Options{Level: gifopt.LevelFast, LossyTargetSize: limit}
		got, err := optimize(opts)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) > limit || len(got) < limit*9/10 {
			t.Errorf("%d bytes, want just under %d", len(got), limit)
		}

		// FitTarget has to give the settings that were used, and leave the GIF alone.
		g, err := gifdecode.Decode(data, 0)
		if err != nil {
			t.Fatal(err)
		}
		found, err := opts.FitTarget(t.Context(), g)
		if err != nil {
			t.Fatal(err)
		}
		if found.LossyTargetSize != 0 || found.LossyMaxColors == 0 {
			t.Errorf("found %+v", found)
		}
		var again bytes.Buffer
		if err := gifopt.OptimizeGIF(t.Context(), &again, g, &found); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(again.Bytes(), got) {
			t.Errorf("the settings FitTarget found give another result, of %d bytes instead of %d", again.Len(), len(got))
		}
	}

	if got, err := optimize(gifopt.Options{LossyTargetSize: 100}); !errors.Is(err, gifopt.ErrTargetSize) || len(got) > 0 {
		t.Errorf("wrote %d bytes, error %v", len(got), err)
	}
	if _, err := optimize(gifopt.Options{LossyTargetSize: -1}); err == nil {
		t.Error("a negative size was accepted")
	}
}

// An input that is small enough is optimized without loss, even if only the input itself fits.
func TestOptimizeTargetSizeFits(t *testing.T) {
	var in, out bytes.Buffer
	if err := gifopt.OptimizeGIF(t.Context(), &in, giftest.Noise(), &gifopt.Options{Level: gifopt.LevelThorough}); err != nil {
		t.Fatal(err)
	}
	opts := &gifopt.Options{Level: gifopt.LevelFast, LossyTargetSize: in.Len()}
	if err := gifopt.Optimize(t.Context(), &out, bytes.NewReader(in.Bytes()), opts); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), in.Bytes()) {
		t.Errorf("got %d bytes, want the %d-byte input", out.Len(), in.Len())
	}
}

func TestOptimizeKeepsSharedColorTable(t *testing.T) {
	for _, f := range giftest.Fixtures() {
		if f.Name != "one-frame-with-own-palette" {
			continue
		}
		var before, after bytes.Buffer
		if err := gifenc.EncodeAll(t.Context(), &before, f.GIF(), nil); err != nil {
			t.Fatal(err)
		}
		if err := gifopt.OptimizeGIF(t.Context(), &after, f.GIF(), nil); err != nil {
			t.Fatal(err)
		}
		if after.Len() > before.Len() {
			t.Errorf("optimizing grew the GIF from %d to %d bytes", before.Len(), after.Len())
		}
		return
	}
	t.Fatal("fixture not found")
}

func TestOptimizeMaxPixels(t *testing.T) {
	const w, h, n = 16, 12, 3 // the size of the first fixture
	var in bytes.Buffer
	if err := gif.EncodeAll(&in, giftest.Fixtures()[0].GIF()); err != nil {
		t.Fatal(err)
	}
	if err := gifopt.Optimize(t.Context(), io.Discard, bytes.NewReader(in.Bytes()), &gifopt.Options{MaxPixels: w * h * n}); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	err := gifopt.Optimize(t.Context(), io.Discard, bytes.NewReader(in.Bytes()), &gifopt.Options{MaxPixels: w*h*n - 1})
	if !errors.Is(err, gifopt.ErrTooManyPixels) {
		t.Errorf("over the limit: got %v, want ErrTooManyPixels", err)
	}

	// Cut off after the first frame's header, so decoding would fail. The limit has to be
	// reported instead, which shows it is checked first.
	truncated := in.Bytes()[:bytes.IndexByte(in.Bytes(), ',')+10]
	err = gifopt.Optimize(t.Context(), io.Discard, bytes.NewReader(truncated), &gifopt.Options{MaxPixels: 1})
	if !errors.Is(err, gifopt.ErrTooManyPixels) {
		t.Errorf("truncated file: got %v, want ErrTooManyPixels", err)
	}
}

func TestOptimizeCanceled(t *testing.T) {
	var in bytes.Buffer
	if err := gif.EncodeAll(&in, giftest.Noise()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out bytes.Buffer
	err := gifopt.Optimize(ctx, &out, &in, &gifopt.Options{
		Progress: func(gifenc.Progress) { cancel() },
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled", err)
	}
	if out.Len() > 0 {
		t.Errorf("%d bytes were written", out.Len())
	}
}
