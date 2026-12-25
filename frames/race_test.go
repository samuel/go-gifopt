package frames

import (
	"fmt"
	"image/gif"
	"math/rand/v2"
	"reflect"
	"testing"

	"samuelks.com/gifopt/internal/giftest"
)

func TestSizeRace(t *testing.T) {
	sizes := []int{9, 7, 5, 8, 5, 6}
	const wantIndex, wantSize = 2, 5 // the first of the smallest
	for range 200 {
		var r sizeRace
		r.reset()
		for _, i := range rand.Perm(len(sizes)) {
			pix := []byte{byte(i)}
			wins := sizes[i] < r.limit(i)
			returned := r.enter(i, sizes[i], pix)
			if kept := len(returned) == 0 || returned[0] != byte(i); kept != wins {
				t.Fatalf("candidate %d won: %t, but limit said %t", i, kept, wins)
			}
		}
		index, pix := r.winner()
		if index != wantIndex || pix[0] != wantIndex || r.limit(wantIndex) != wantSize {
			t.Fatalf("got candidate %d with pixels %v and a limit of %d, want candidate %d of size %d",
				index, pix, r.limit(wantIndex), wantIndex, wantSize)
		}
	}
}

func TestParallel(t *testing.T) {
	for _, workers := range []int{0, 1, 3, 50} {
		calls := make([]int, 20)
		busy := make([]bool, 50)
		parallel(workers, len(calls), func(worker, i int) {
			if busy[worker] {
				t.Errorf("worker %d is used twice at once", worker)
			}
			busy[worker] = true
			calls[i]++
			busy[worker] = false
		})
		for i, n := range calls {
			if n != 1 {
				t.Errorf("%d workers: %d was called %d times", workers, i, n)
			}
		}
	}
}

// The output must not depend on Concurrency.
func TestOptimizeConcurrency(t *testing.T) {
	seeds := uint64(150)
	if testing.Short() {
		seeds = 40
	}
	for _, cfg := range []Config{{}, {LossyTransparencyTolerance: 8}, {LossyColorTolerance: 40}, {DisableFrameCompressibilityCheck: true}} {
		t.Run(fmt.Sprintf("%+v", cfg), func(t *testing.T) {
			t.Parallel()
			for seed := range seeds {
				optimize := func(concurrency int) *gif.GIF {
					g := giftest.Random(giftest.RandomInput(seed))
					Scale(g, 10) // large enough to use goroutines
					cfg := cfg
					cfg.Concurrency = concurrency
					if err := Optimize(t.Context(), g, cfg); err != nil {
						t.Fatal(err)
					}
					return g
				}
				want := optimize(1)
				for _, concurrency := range []int{2, 5, 0} {
					if got := optimize(concurrency); !reflect.DeepEqual(got, want) {
						t.Fatalf("seed %d: the output with concurrency %d differs from that with 1", seed, concurrency)
					}
				}
			}
		})
	}
}
