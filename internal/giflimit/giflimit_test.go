package giflimit_test

import (
	"bytes"
	"errors"
	"image"
	"image/gif"
	"math"
	"slices"
	"testing"

	"samuelks.com/gifopt/internal/giflimit"
	"samuelks.com/gifopt/internal/giftest"
)

func TestCheck(t *testing.T) {
	corners := []image.Rectangle{image.Rect(0, 0, 1, 1), image.Rect(99, 99, 100, 100)}
	stacked := []image.Rectangle{image.Rect(0, 0, 10, 10), image.Rect(0, 0, 10, 10)}
	for _, tc := range []struct {
		name   string
		frames []image.Rectangle
		limit  int
		ok     bool
	}{
		{"no limit", stacked, 0, true},
		{"negative is no limit", stacked, -1, true},
		{"total at the limit", stacked, 200, true},
		{"total over the limit", stacked, 199, false},
		{"span at the limit", corners, 10000, true},
		{"span over the limit", corners, 9999, false},
		{"no frames", nil, 1, true},
		{"overflow", []image.Rectangle{image.Rect(0, 0, math.MaxInt, math.MaxInt)}, math.MaxInt, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := giflimit.Check(tc.frames, tc.limit)
			if tc.ok && err != nil {
				t.Errorf("rejected: %v", err)
			}
			if !tc.ok && !errors.Is(err, giflimit.ErrTooManyPixels) {
				t.Errorf("got %v, want ErrTooManyPixels", err)
			}
		})
	}
}

func bounds(g *gif.GIF) []image.Rectangle {
	var rs []image.Rectangle
	for _, im := range g.Image {
		rs = append(rs, im.Rect)
	}
	return rs
}

func TestFramesMatchesDecoder(t *testing.T) {
	for _, f := range giftest.Fixtures() {
		if f.Unencodable {
			continue
		}
		var buf bytes.Buffer
		if err := gif.EncodeAll(&buf, f.GIF()); err != nil {
			t.Fatal(err)
		}
		if got, want := giflimit.Frames(buf.Bytes()), bounds(f.GIF()); !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", f.Name, got, want)
		}
	}
}

// FuzzFrames checks that no file makes the decoder return a frame Frames missed.
func FuzzFrames(f *testing.F) {
	encode := func(g *gif.GIF) []byte {
		var buf bytes.Buffer
		if err := gif.EncodeAll(&buf, g); err != nil {
			f.Fatal(err)
		}
		return buf.Bytes()
	}
	for seed := range uint64(20) {
		f.Add(encode(giftest.Random(giftest.RandomInput(seed))))
	}
	// Extensions, put between the header and the first block of a file with no global
	// color table.
	base := encode(giftest.Fixtures()[0].GIF())
	header := slices.Clone(base[:13])
	tableSize := 3 << (1 + header[10]&7)
	for _, ext := range []string{
		"\x21\xFE\x03abc\x00",
		"\x21\x01\x0C0123456789ab\x02hi\x00",
		"\x21\x01\x050123456789ab\x00", // a wrong size, which the decoder ignores
		"\x21\xFF\x0BNETSCAPE2.0\x03\x01\x00\x00\x00",
		"\x21\xFF\x00\x02hi\x00",
	} {
		f.Add(slices.Concat(base[:13+tableSize], []byte(ext), base[13+tableSize:]))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		found := giflimit.Frames(data)
		if giflimit.Check(found, 1<<20) != nil {
			return // too large to decode here
		}
		g, err := gif.DecodeAll(bytes.NewReader(data))
		if err != nil {
			return
		}
		if want := bounds(g); !slices.Equal(found, want) {
			t.Errorf("got %v, want %v", found, want)
		}
	})
}
