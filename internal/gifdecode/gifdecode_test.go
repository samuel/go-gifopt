package gifdecode

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"slices"
	"testing"

	"samuelks.com/gifopt/internal/giflimit"
	"samuelks.com/gifopt/internal/giftest"
)

func TestDecodeDisposal(t *testing.T) {
	pal := color.Palette{color.Black, color.White}
	im := image.NewPaletted(image.Rect(0, 0, 2, 2), pal)
	// The encoder leaves the extension out for an opaque frame with no delay and no
	// disposal method.
	for _, want := range [][]byte{
		{gif.DisposalNone, gif.DisposalBackground, 0, gif.DisposalNone},
		{gif.DisposalPrevious, 0, 0, gif.DisposalBackground},
		{0, 4, 0},
	} {
		g := &gif.GIF{Disposal: want}
		for range want {
			g.Image = append(g.Image, im)
			g.Delay = append(g.Delay, 0)
		}
		var buf bytes.Buffer
		if err := gif.EncodeAll(&buf, g); err != nil {
			t.Fatal(err)
		}
		got, err := Decode(buf.Bytes(), 0)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.Disposal, want) {
			t.Errorf("got disposal %v, want %v", got.Disposal, want)
		}
	}
}

func TestDecodeMaxPixels(t *testing.T) {
	var buf bytes.Buffer
	im := image.NewPaletted(image.Rect(0, 0, 10, 10), color.Palette{color.Black, color.White})
	if err := gif.Encode(&buf, im, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(buf.Bytes(), 100); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	if _, err := Decode(buf.Bytes(), 99); !errors.Is(err, giflimit.ErrTooManyPixels) {
		t.Errorf("over the limit: got %v, want ErrTooManyPixels", err)
	}
}

func frameBounds(g *gif.GIF) []image.Rectangle {
	var rs []image.Rectangle
	for _, im := range g.Image {
		rs = append(rs, im.Rect)
	}
	return rs
}

func TestScanMatchesDecoder(t *testing.T) {
	for _, f := range giftest.Fixtures() {
		if f.Unencodable {
			continue
		}
		var buf bytes.Buffer
		if err := gif.EncodeAll(&buf, f.GIF()); err != nil {
			t.Fatal(err)
		}
		got, _ := scan(buf.Bytes())
		if want := frameBounds(f.GIF()); !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", f.Name, got, want)
		}
	}
}

// FuzzScan checks that no file makes the decoder return a frame scan missed.
func FuzzScan(f *testing.F) {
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
		found, _ := scan(data)
		if giflimit.Check(found, 1<<20) != nil {
			return // too large to decode here
		}
		g, err := gif.DecodeAll(bytes.NewReader(data))
		if err != nil {
			return
		}
		if want := frameBounds(g); !slices.Equal(found, want) {
			t.Errorf("got %v, want %v", found, want)
		}
	})
}
