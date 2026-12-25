package frames

import (
	"sync"
	"sync/atomic"
)

// maxEntrants is how many candidates a sizeRace can tell apart.
const maxEntrants = 16

// sizeRace finds the smallest of several candidates that are measured in any order, or at
// once. Among equal sizes the lowest index wins, so the result does not depend on timing.
type sizeRace struct {
	// best is size*maxEntrants + index for the best candidate so far.
	best atomic.Int64

	mu  sync.Mutex
	pix []byte // the best candidate's pixels
}

// noEntrant is larger than the best value of any candidate, with room to spare for
// arithmetic on the sizes below it.
const noEntrant = 1 << 58

func (r *sizeRace) reset() {
	r.best.Store(noEntrant)
	r.pix = nil
}

// limit returns the size a candidate has to be under to win against the best so far. It
// only ever goes down.
func (r *sizeRace) limit(index int) int {
	return int((r.best.Load() - int64(index) + maxEntrants - 1) / maxEntrants)
}

// enter records a candidate and returns the pixels that are no longer needed: its own if
// it lost, or those of the one it replaces.
func (r *sizeRace) enter(index, size int, pix []byte) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := int64(size)*maxEntrants + int64(index)
	if v >= r.best.Load() {
		return pix
	}
	r.best.Store(v)
	pix, r.pix = r.pix, pix
	return pix
}

// winner returns the best candidate. There must have been one.
func (r *sizeRace) winner() (index, size int, pix []byte) {
	v := r.best.Load()
	return int(v % maxEntrants), int(v / maxEntrants), r.pix
}

// parallel calls fn for every i in [0,n), on up to workers goroutines, and returns when
// all calls have. worker, in [0,workers), is different for calls that run at once.
func parallel(workers, n int, fn func(worker, i int)) {
	workers = min(workers, n)
	if workers <= 1 {
		for i := range n {
			fn(0, i)
		}
		return
	}
	var next atomic.Int64
	run := func(worker int) {
		for i := int(next.Add(1)) - 1; i < n; i = int(next.Add(1)) - 1 {
			fn(worker, i)
		}
	}
	var wg sync.WaitGroup
	for worker := 1; worker < workers; worker++ {
		wg.Go(func() { run(worker) })
	}
	run(0)
	wg.Wait()
}
