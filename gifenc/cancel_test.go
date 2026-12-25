package gifenc_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color/palette"
	stdgif "image/gif"
	"io"
	"math/rand/v2"
	"testing"

	"samuelks.com/gifopt/gifenc"
)

// noiseGIF returns a GIF with one w x w frame of random pixels for each w.
func noiseGIF(widths ...int) *stdgif.GIF {
	rnd := rand.New(rand.NewPCG(1, 2))
	g := &stdgif.GIF{}
	for _, w := range widths {
		im := image.NewPaletted(image.Rect(0, 0, w, w), palette.Plan9)
		for i := range im.Pix {
			im.Pix[i] = byte(rnd.IntN(256))
		}
		g.Image = append(g.Image, im)
		g.Delay = append(g.Delay, 10)
		g.Config.Width, g.Config.Height = max(g.Config.Width, w), max(g.Config.Height, w)
	}
	return g
}

func TestEncodeAllCanceledBefore(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var buf bytes.Buffer
	if err := gifenc.EncodeAll(ctx, &buf, noiseGIF(8), nil); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled", err)
	}
	if buf.Len() > 0 {
		t.Errorf("%d bytes were written", buf.Len())
	}
}

// Both a canceled context and a failed write have to stop the frames in progress, and
// nothing may still be running once EncodeAll returns.
func TestEncodeAllStopsEarly(t *testing.T) {
	errWrite := errors.New("write failed")
	for _, concurrency := range []int{1, 2, 8} {
		for _, tc := range []struct {
			name string
			w    io.Writer
			want error
		}{
			{"canceled", io.Discard, context.Canceled},
			{"failed write", failingWriter{errWrite}, errWrite},
		} {
			ctx, cancel := context.WithCancel(t.Context())
			var last gifenc.Progress
			returned := false
			// The first frame is done long before the second, and is large enough not to
			// stay in a write buffer.
			err := gifenc.EncodeAll(ctx, tc.w, noiseGIF(70, 600), &gifenc.Options{
				Concurrency: concurrency,
				Progress: func(p gifenc.Progress) {
					if returned {
						t.Error("progress was reported after EncodeAll returned")
					}
					last = p
					if errors.Is(tc.want, context.Canceled) && p.FramesDone > 0 {
						cancel()
					}
				},
			})
			returned = true
			cancel()
			if !errors.Is(err, tc.want) {
				t.Errorf("%s, concurrency %d: got %v, want %v", tc.name, concurrency, err, tc.want)
			}
			if last.BytesDone >= last.BytesTotal || last.FramesDone != 1 {
				t.Errorf("%s, concurrency %d: %d of %d bytes and %d frames were done, want it to stop during the second frame",
					tc.name, concurrency, last.BytesDone, last.BytesTotal, last.FramesDone)
			}
		}
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }
