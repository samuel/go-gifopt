package frames_test

import (
	"fmt"
	"image/gif"
	"testing"

	"samuelks.com/gifopt/internal/giftest"
)

// randomRuns is how many random GIFs TestOptimizeIsLosslessRandom checks per config.
const randomRuns = 2000

// checkRandom runs the gate on the GIF giftest.Random builds from data. The reference
// is the GIF as built: image/gif decodes a frame that has no graphic control extension
// with the previous frame's disposal method, so a decoded copy can render differently.
func checkRandom(t *testing.T, data []byte, config int) {
	t.Helper()
	cfg := configs[config]
	c := visualCase{
		name: "random",
		load: func(*testing.T) *gif.GIF { return giftest.Random(data) },
	}
	runGate(t, c, cfg.name, cfg.cfg, cfg.lossy, cfg.tolerance, encodeGifencCoarse)
}

// TestOptimizeIsLosslessRandom runs the gate on a fixed set of random GIFs.
func TestOptimizeIsLosslessRandom(t *testing.T) {
	for i, cfg := range configs {
		if cfg.lossy {
			// Its bound is a share of the canvas, too small to hold on tiny ones.
			continue
		}
		t.Run(cfg.name, func(t *testing.T) {
			t.Parallel()
			for seed := range uint64(randomRuns) {
				ok := t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
					checkRandom(t, giftest.RandomInput(seed), i)
				})
				if !ok {
					return // one failure per config is enough to act on
				}
			}
		})
	}
}

// FuzzOptimizeIsLossless searches for a GIF that Optimize changes the look of:
//
//	go test ./frames -run '^$' -fuzz FuzzOptimizeIsLossless -fuzztime 1m
func FuzzOptimizeIsLossless(f *testing.F) {
	for i := range configs {
		f.Add(giftest.RandomInput(uint64(i)), uint8(i))
	}
	f.Fuzz(func(t *testing.T, data []byte, config uint8) {
		i := int(config) % len(configs)
		if configs[i].lossy {
			t.Skip("bounded by a share of the canvas, too small to hold on tiny ones")
		}
		checkRandom(t, data, i)
	})
}
