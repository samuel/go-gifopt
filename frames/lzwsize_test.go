package frames

import (
	"bytes"
	"compress/lzw"
	"image"
	"math"
	"math/rand/v2"
	"testing"

	"samuelks.com/gifopt/internal/gifpix"
)

// compressedSize is what compress/lzw writes for pix.
func compressedSize(tb testing.TB, pix []byte, litWidth int) int {
	tb.Helper()
	var buf bytes.Buffer
	w := lzw.NewWriter(&buf, lzw.LSB, litWidth)
	if _, err := w.Write(pix); err != nil {
		tb.Fatal(err)
	}
	if err := w.Close(); err != nil {
		tb.Fatal(err)
	}
	return buf.Len()
}

func checkSizer(tb testing.TB, s *lzwSizer, pix []byte, litWidth int) {
	tb.Helper()
	want := compressedSize(tb, pix, litWidth)
	for _, tc := range []struct {
		limit int
		ok    bool
	}{{math.MaxInt, true}, {want + 1, true}, {want, false}, {1, false}} {
		got, ok := s.size(pix, litWidth, func() int { return tc.limit })
		if ok != tc.ok || (ok && got != want) {
			tb.Fatalf("%d pixels, width %d, limit %d: got %d, %t, want %d, %t",
				len(pix), litWidth, tc.limit, got, ok, want, tc.ok)
		}
	}
}

func TestLZWSizerMatchesCompressLZW(t *testing.T) {
	var s lzwSizer
	rnd := rand.New(rand.NewPCG(1, 2))
	for litWidth := 2; litWidth <= 8; litWidth++ {
		checkSizer(t, &s, nil, litWidth)
		// Noise adds a code for nearly every pixel, so these lengths end the data at every
		// point around a change of code width and a full dictionary.
		noise := make([]byte, 12000)
		for i := range noise {
			noise[i] = byte(rnd.IntN(1 << litWidth))
		}
		for n := 1; n < 700; n++ {
			checkSizer(t, &s, noise[:n], litWidth)
		}
		for n := 700; n < len(noise); n += 7 {
			checkSizer(t, &s, noise[:n], litWidth)
		}
		for _, maxRun := range []int{2, 50, 5000} {
			var runs []byte
			for len(runs) < 200000 {
				runs = append(runs, bytes.Repeat([]byte{byte(rnd.IntN(1 << litWidth))}, 1+rnd.IntN(maxRun))...)
			}
			checkSizer(t, &s, runs, litWidth)
		}
	}
}

func FuzzLZWSizer(f *testing.F) {
	f.Add([]byte("abcabcabcabc"), uint8(8), uint8(0))
	f.Fuzz(func(t *testing.T, pix []byte, width, repeat uint8) {
		litWidth := 2 + int(width)%7
		for i := range pix {
			pix[i] &= 1<<litWidth - 1
		}
		checkSizer(t, new(lzwSizer), bytes.Repeat(pix, 1+int(repeat)), litWidth)
	})
}

func TestLZWSizerImageSize(t *testing.T) {
	// Only the visible pixels count, not the padding of a sub-image's rows.
	full := image.NewPaletted(image.Rect(0, 0, 8, 4), testPalette())
	for i := range full.Pix {
		full.Pix[i] = byte(i % 3)
	}
	sub := full.SubImage(image.Rect(2, 1, 6, 3)).(*image.Paletted)
	want := compressedSize(t, []byte{1, 2, 0, 1, 0, 1, 2, 0}, gifpix.LitWidth(sub))
	if got, ok := new(lzwSizer).imageSize(sub, func() int { return math.MaxInt }); !ok || got != want {
		t.Errorf("got %d, %t, want %d", got, ok, want)
	}
}
