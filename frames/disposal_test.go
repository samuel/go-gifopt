package frames

import (
	"image"
	"image/color"
	"image/gif"
	"slices"
	"testing"

	"samuelks.com/gifopt/gifdiff"
)

// spriteAnimation is noise with a sprite that is somewhere else in every frame but the
// first and those in absent, where there is none. hole makes the middle of the noise
// transparent.
func spriteAnimation(n int, hole bool, absent ...int) *gif.GIF {
	const size = 40
	pal := append(grays(100, 32), color.RGBA{R: 200, A: 0xFF}, color.RGBA{G: 200, A: 0xFF}, color.RGBA{})
	var ims []*image.Paletted
	delays := make([]int, n)
	disposal := make([]byte, n)
	for f := range n {
		im := noise(1, size, size, 32, pal)
		if hole {
			for y := 10; y < 30; y++ {
				for x := 14; x < 26; x++ {
					im.Pix[y*size+x] = 34
				}
			}
		}
		if f > 0 && !slices.Contains(absent, f) {
			for i := range 64 {
				im.Pix[(12+i/8)*size+(f*11)%32+i%8] = byte(32 + i*i/5%2)
			}
		}
		ims = append(ims, im)
		delays[f] = 10 + f
		disposal[f] = gif.DisposalBackground
	}
	g := testGIF(ims, delays, size, size)
	g.Disposal = disposal
	return g
}

func TestOptimizeChoosesDisposalPrevious(t *testing.T) {
	const none, background, previous = gif.DisposalNone, gif.DisposalBackground, gif.DisposalPrevious
	for _, tc := range []struct {
		name  string
		build func() *gif.GIF
		cfg   Config
		want  []byte
	}{
		{
			"what a sprite covered comes back",
			func() *gif.GIF { return spriteAnimation(4, false) }, Config{},
			[]byte{none, previous, previous, none},
		},
		{
			"over transparency, where the sprite has to be erased",
			func() *gif.GIF { return spriteAnimation(4, true) }, Config{},
			[]byte{none, previous, previous, none},
		},
		{
			"a frame that only takes the sprite away",
			func() *gif.GIF { return spriteAnimation(4, false, 2) }, Config{},
			[]byte{none, previous, none, none},
		},
		{
			"with a tolerance",
			func() *gif.GIF { return spriteAnimation(4, false, 2) }, Config{LossyColorTolerance: 3},
			[]byte{none, previous, none, none},
		},
		{
			"turned off",
			func() *gif.GIF { return spriteAnimation(4, false) }, Config{DisableDisposalSelection: true},
			[]byte{none, none, none, none},
		},
		{
			"turned off, but something has to be erased",
			func() *gif.GIF { return spriteAnimation(3, true) }, Config{DisableDisposalSelection: true},
			[]byte{none, background, none},
		},
		{
			// The first frame is cleared rather than taken back.
			"after the first frame",
			func() *gif.GIF {
				g := spriteAnimation(3, true)
				g.Image, g.Delay, g.Disposal = g.Image[1:], g.Delay[1:], g.Disposal[1:]
				return g
			}, Config{},
			[]byte{background, none},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := tc.build()
			if err := Optimize(t.Context(), g, tc.cfg); err != nil {
				t.Fatal(err)
			}
			res := gifdiff.Compare(tc.build(), g).Beyond(tc.cfg.LossyColorTolerance)
			if res.HasVisualDiff() {
				t.Errorf("the result renders differently: %v", res.VisualMessages())
			}
			if !slices.Equal(g.Disposal, tc.want) {
				t.Errorf("disposal: got %v, want %v", g.Disposal, tc.want)
			}
			for i, d := range g.Disposal[:len(g.Disposal)-1] {
				if d != previous {
					continue
				}
				if next := g.Image[i+1].Rect; next.Dx()*next.Dy() > 64 {
					t.Errorf("frame %d paints %v although the sprite before it was taken back", i+1, next)
				}
			}
		})
	}
}
