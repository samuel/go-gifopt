package gifenc_test

import (
	"bufio"
	"bytes"
	"image"
	"image/color"
	stdgif "image/gif"
	"testing"

	"samuelks.com/gifopt/gifenc"
)

func makeTestGIF() *stdgif.GIF {
	pal := color.Palette{
		color.RGBA{0, 0, 0, 255},
		color.RGBA{255, 0, 0, 255},
		color.RGBA{0, 255, 0, 255},
		color.RGBA{0, 0, 255, 255},
	}
	frame := func() *image.Paletted {
		img := image.NewPaletted(image.Rect(0, 0, 8, 8), pal)
		for i := range img.Pix {
			img.Pix[i] = byte(i % len(pal))
		}
		return img
	}
	return &stdgif.GIF{
		Image: []*image.Paletted{frame(), frame()},
		Delay: []int{10, 10},
	}
}

func TestEncodeAll_roundtrip(t *testing.T) {
	g := makeTestGIF()
	var buf bytes.Buffer
	if err := gifenc.EncodeAll(t.Context(), &buf, g, nil); err != nil {
		t.Fatalf("EncodeAll: %v", err)
	}
	out, err := stdgif.DecodeAll(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("DecodeAll: %v", err)
	}
	if len(out.Image) != len(g.Image) {
		t.Fatalf("frame count: got %d, want %d", len(out.Image), len(g.Image))
	}
	for fi, wantFrame := range g.Image {
		gotFrame := out.Image[fi]
		if !gotFrame.Rect.Eq(wantFrame.Rect) {
			t.Errorf("frame %d rect: got %v, want %v", fi, gotFrame.Rect, wantFrame.Rect)
		}
		if len(gotFrame.Pix) != len(wantFrame.Pix) {
			t.Fatalf("frame %d pix len: got %d, want %d", fi, len(gotFrame.Pix), len(wantFrame.Pix))
		}
		for i, p := range wantFrame.Pix {
			if gotFrame.Pix[i] != p {
				t.Errorf("frame %d pix[%d]: got %d, want %d", fi, i, gotFrame.Pix[i], p)
				break
			}
		}
	}
}

func TestEncode_singleFrame(t *testing.T) {
	pal := color.Palette{
		color.RGBA{0, 0, 0, 255},
		color.RGBA{255, 255, 255, 255},
	}
	img := image.NewPaletted(image.Rect(0, 0, 4, 4), pal)
	for i := range img.Pix {
		img.Pix[i] = byte(i % 2)
	}

	var buf bytes.Buffer
	if err := gifenc.Encode(t.Context(), &buf, img, nil); err != nil {
		t.Fatalf("Encode: %v", err)
	}

	out, err := stdgif.DecodeAll(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("DecodeAll: %v", err)
	}
	if len(out.Image) != 1 {
		t.Fatalf("expected 1 frame, got %d", len(out.Image))
	}
}

func TestEncodeAll_matchesStdlib(t *testing.T) {
	// Output must be decodable to the same pixels as stdlib output.
	g := makeTestGIF()

	var stdBuf bytes.Buffer
	stdGIF := &stdgif.GIF{
		Image: g.Image,
		Delay: g.Delay,
	}
	if err := stdgif.EncodeAll(&stdBuf, stdGIF); err != nil {
		t.Fatalf("stdlib EncodeAll: %v", err)
	}
	var optBuf bytes.Buffer
	if err := gifenc.EncodeAll(t.Context(), &optBuf, g, nil); err != nil {
		t.Fatalf("gifenc EncodeAll: %v", err)
	}

	stdOut, _ := stdgif.DecodeAll(bytes.NewReader(stdBuf.Bytes()))
	optOut, _ := stdgif.DecodeAll(bytes.NewReader(optBuf.Bytes()))

	for fi := range stdOut.Image {
		sf := stdOut.Image[fi]
		of := optOut.Image[fi]
		if !bytes.Equal(sf.Pix, of.Pix) {
			t.Errorf("frame %d pixels differ between stdlib and gifenc", fi)
		}
	}
}

func TestEncodeAll_severalTransparentEntries(t *testing.T) {
	pal := color.Palette{
		color.RGBA{R: 255, A: 255},
		color.RGBA{},
		color.NRGBA{G: 255},
	}
	im := image.NewPaletted(image.Rect(0, 0, 3, 1), pal)
	copy(im.Pix, []byte{0, 1, 2})

	var buf bytes.Buffer
	if err := gifenc.EncodeAll(t.Context(), &buf, &stdgif.GIF{Image: []*image.Paletted{im}, Delay: []int{0}}, nil); err != nil {
		t.Fatal(err)
	}
	out, err := stdgif.DecodeAll(&buf)
	if err != nil {
		t.Fatal(err)
	}
	for x, wantAlpha := range []uint32{0xFFFF, 0, 0} {
		if _, _, _, a := out.Image[0].At(x, 0).RGBA(); a != wantAlpha {
			t.Errorf("pixel %d: alpha %#x, want %#x", x, a, wantAlpha)
		}
	}
	if !bytes.Equal(im.Pix, []byte{0, 1, 2}) {
		t.Errorf("the input image was modified: %v", im.Pix)
	}
}

func TestEncodeAll_rejectsInvalid(t *testing.T) {
	for name, breakIt := range map[string]func(*stdgif.GIF){
		"no images":            func(g *stdgif.GIF) { g.Image, g.Delay = nil, nil },
		"nil first image":      func(g *stdgif.GIF) { g.Image[0] = nil },
		"nil image":            func(g *stdgif.GIF) { g.Image[1] = nil },
		"index out of range":   func(g *stdgif.GIF) { g.Image[1].Pix[3] = 9 },
		"nil color":            func(g *stdgif.GIF) { g.Image[1].Palette = color.Palette{nil, nil, nil, nil} },
		"image off the screen": func(g *stdgif.GIF) { g.Image[1].Rect = image.Rect(1, 0, 9, 8) },
		"screen too wide":      func(g *stdgif.GIF) { g.Config = image.Config{Width: 65536, Height: 8} },
		"loop count too large": func(g *stdgif.GIF) { g.LoopCount = 65536 },
		"disposal too large":   func(g *stdgif.GIF) { g.Disposal = []byte{0, 8} },
		"delay too large":      func(g *stdgif.GIF) { g.Delay[1] = 65536 },
		"negative delay":       func(g *stdgif.GIF) { g.Delay[1] = -1 },
		"not a palette": func(g *stdgif.GIF) {
			g.Config = image.Config{ColorModel: color.RGBAModel, Width: 8, Height: 8}
		},
		"global palette too large": func(g *stdgif.GIF) {
			g.Config = image.Config{ColorModel: make(color.Palette, 257), Width: 8, Height: 8}
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := makeTestGIF()
			breakIt(g)
			// EncodeAll uses a *bufio.Writer as it is, so a partial header would show.
			w := bufio.NewWriter(&bytes.Buffer{})
			if err := gifenc.EncodeAll(t.Context(), w, g, nil); err == nil {
				t.Error("accepted")
			}
			if n := w.Buffered(); n > 0 {
				t.Errorf("%d bytes written before the error", n)
			}
		})
	}

	t.Run("nil", func(t *testing.T) {
		if err := gifenc.EncodeAll(t.Context(), &bytes.Buffer{}, nil, nil); err == nil {
			t.Error("accepted")
		}
	})
}
