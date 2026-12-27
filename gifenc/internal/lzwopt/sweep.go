package lzwopt

import (
	"context"
	"math"
	"slices"
)

// split is a place a swept block could end: the block from the swept position to the one
// at index end costs bits, terminator included.
type split struct {
	end       int
	bits      int
	tokens    int
	nongreedy int
}

// scanResult is what scanning one candidate block records. Scanning walks the
// dictionary, which is nearly all the work of the sweep, and depends only on the data,
// so blocks can be scanned in any order and on any goroutine. Only resolve, which
// prices the splits against the blocks after them, has to run in sweep order.
type scanResult struct {
	splits []split
	// tokens is how many tokens were scanned, and reachedEnd whether they reached the
	// last place the block could end.
	tokens     int
	reachedEnd bool
}

// covers reports whether the scan went as far as a scan bounded at limit tokens would
// have. Such a scan stops at the first token at or past limit that follows a split.
func (r *scanResult) covers(limit int) bool {
	return r.reachedEnd || max(r.splits[0].tokens, limit) <= r.tokens
}

// bestBlock is the cheapest block found from a swept position. end is the index of the
// position it ends at, and totalBits what it and every block after it cost.
type bestBlock struct {
	end       int
	totalBits int64
	tokens    int
	nongreedy int
}

// resolve updates best for the block scanned from the position at index from, considering
// the splits a scan bounded at limit tokens would have recorded.
func resolve(best []bestBlock, from int, r *scanResult, limit int) {
	last := max(r.splits[0].tokens, limit)
	for _, s := range r.splits {
		if s.tokens > last {
			break
		}
		// Every block after this one has been resolved already, since the sweep runs
		// right to left. The entry for the end of the data is zero, the base case.
		// Only bits are counted: sub-block length bytes depend only on the total bits,
		// so they cannot change which split wins.
		cost := int64(s.bits) + best[s.end].totalBits
		if best[from].totalBits == 0 || cost < best[from].totalBits {
			best[from] = bestBlock{
				end:       s.end,
				totalBits: cost,
				tokens:    s.tokens,
				nongreedy: s.nongreedy,
			}
		}
	}
}

// Workers bounds how many goroutines search at once across any number of concurrent
// Encode calls. Each call counts as one while it runs, and borrows idle workers to
// scan its sweep ahead of itself. While every worker is busy with a call of its own,
// as when there are more frames to encode than workers, nothing is borrowed and each
// sweep runs on its own goroutine; once some fall idle, as when the last frames are
// being encoded, the remaining calls use them.
//
// The output does not depend on whether Workers is used or how many workers it has.
type Workers struct {
	tokens chan struct{}
}

// NewWorkers returns Workers allowing n searches at once, at least 1.
func NewWorkers(n int) *Workers {
	return &Workers{tokens: make(chan struct{}, max(n, 1))}
}

func (w *Workers) acquire(ctx context.Context) error {
	select {
	case w.tokens <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *Workers) tryAcquire() bool {
	select {
	case w.tokens <- struct{}{}:
		return true
	default:
		return false
	}
}

func (w *Workers) release() { <-w.tokens }

// sweepJob is a block scan handed to a borrowed worker.
type sweepJob struct {
	result   scanResult
	done     chan struct{}
	borrowed bool
}

// resetSizes are the dictionary sizes at which common encoders start over. A lossy encoder
// changes pixels to match its own dictionary, and most of those matches are lost unless
// the dictionary is reset at exactly the same places, which are rarely multiples of the
// alignment.
var resetSizes = [...]int{maxDictionary - 2, maxDictionary}

// sweepPositions returns the positions the sweep considers, in order: every multiple of
// alignment, every place a greedy encoder resetting at one of resetSizes would start over,
// and the end of the data, where a block can end but not start. If ctx is done, some may
// be missing.
func (e *lzwEncoder) sweepPositions(ctx context.Context, alignment int) []int {
	n := len(e.data)
	positions := make([]int, 0, n/alignment+2)
	for pos := 0; pos < n; pos += alignment {
		positions = append(positions, pos)
	}
	// Every position is there already when alignment is 1.
	if alignment > 1 {
		for _, size := range resetSizes {
			if size <= e.maxDict {
				positions = e.appendResets(ctx, positions, size)
			}
		}
	}
	positions = append(positions, n)
	slices.Sort(positions)
	return slices.Compact(positions)
}

// sweepPlan is what one sweep considers.
type sweepPlan struct {
	// positions are where a block can start or end, in order. The last is the end of the
	// data, where a block can only end.
	positions []int
	// reach limits how far blocks are scanned: one from positions[i] can end only at
	// positions[:reach[i]]. If it is nil, tokens are the only limit.
	reach []int
	// greedy is whether to try only greedy matching from each position, and only
	// non-greedy where it is false. If it is nil, the options decide, and both are tried
	// with SmartGreedy.
	greedy []bool
}

// endsFrom returns the positions a block from positions[start] can end at, and any
// before it.
func (p *sweepPlan) endsFrom(start int) []int {
	if p.reach == nil {
		return p.positions
	}
	return p.positions[:p.reach[start]]
}

// Refining sweeps again near the chosen splits, at refineDivisor times the resolution of
// the sweep before, until it considers single bytes. It tries refineSteps positions on
// each side of a split, which is up to where the sweep before had its next one.
const (
	refineDivisor = 4
	refineSteps   = refineDivisor - 1
)

// refine plans a sweep of positions step apart around the splits that best, the result of
// sweeping p, chose. It includes those splits, with the matching chosen for their blocks,
// so the new sweep can't come out larger.
func (p *sweepPlan) refine(best []bestBlock, step int, opts Options) *sweepPlan {
	// chosen are the starts of the chosen blocks, and the end of the data.
	var chosen []int
	var greedy []bool
	last := len(p.positions) - 1
	for i := 0; i < last; i = best[i].end {
		chosen = append(chosen, p.positions[i])
		greedy = append(greedy, best[i].nongreedy == 0)
	}
	n := p.positions[last]
	chosen = append(chosen, n)

	positions := []int{0, n}
	for _, c := range chosen[1 : len(chosen)-1] {
		for k := -refineSteps; k <= refineSteps; k++ {
			if pos := c + k*step; pos > 0 && pos < n {
				positions = append(positions, pos)
			}
		}
	}
	slices.Sort(positions)
	fine := &sweepPlan{positions: slices.Compact(positions)}

	starts := len(fine.positions) - 1
	fine.reach = make([]int, starts)
	if opts.NonGreedy && opts.SmartGreedy {
		fine.greedy = make([]bool, starts)
	}
	nearest := 0
	for i, pos := range fine.positions[:starts] {
		// A block can end anywhere around the first split that isn't its own start.
		next, _ := slices.BinarySearch(chosen, pos+refineSteps*step+1)
		next = min(next, len(chosen)-1)
		fine.reach[i], _ = slices.BinarySearch(fine.positions, chosen[next]+refineSteps*step+1)
		if fine.greedy != nil {
			for nearest+1 < len(greedy) && chosen[nearest+1]-pos <= pos-chosen[nearest] {
				nearest++
			}
			fine.greedy[i] = greedy[nearest]
		}
	}
	return fine
}

// sweep finds the cheapest way to split the data at the positions in p, going from right to
// left. The result has the best block from each position, and a zero entry for the end of
// the data. It borrows idle workers from w when it is non-nil. It checks ctx before each
// block, and no borrowed worker is still running when it returns.
func (e *lzwEncoder) sweep(ctx context.Context, p *sweepPlan, opts Options, w *Workers) ([]bestBlock, error) {
	n := len(e.data)
	positions := p.positions
	best := make([]bestBlock, len(positions))
	// starts is how many of the positions a block can start at.
	starts := len(positions) - 1

	// Without a bound, every swept position is encoded to the end of the data, which
	// makes the sweep quadratic in the frame size.
	//
	// The bound starts at the floor and grows to twice the longest block the sweep has
	// chosen. That is safe because the sweep runs right to left: blocks near the end
	// are short and grow smoothly, so the bound has grown past a long block by the time
	// one is needed.
	tokenLimit := dpSaturationSlack * e.maxDict
	if p.reach != nil {
		tokenLimit = math.MaxInt
	}

	// Non-greedy matching can pollute the dictionary with duplicate entries and come out
	// larger, so SmartGreedy scans each block both ways. Both have to be resolved before
	// moving on, because the blocks before this one are priced by the better of the two.
	scans := 1
	if opts.SmartGreedy && opts.NonGreedy && p.greedy == nil {
		scans = 2
	}
	// Job k scans the block at position k/scans, counted from the right.
	total := scans * starts
	jobStart := func(k int) int { return starts - 1 - k/scans }
	jobOpts := func(k int) Options {
		o := opts
		o.StartWithClearCode = false
		if p.greedy != nil {
			o.NonGreedy = !p.greedy[jobStart(k)]
		} else if k%scans == 1 {
			o.NonGreedy = false
		}
		return o
	}

	// Borrowed workers scan ahead of resolution, each bounded by the token limit when
	// it was handed out. The limit only grows, so a scan that stopped short of the
	// limit it is resolved under is redone here; that is rare, because the limit grows
	// slowly.
	var jobs []sweepJob
	if w != nil {
		jobs = make([]sweepJob, cap(w.tokens))
		for i := range jobs {
			jobs[i].done = make(chan struct{}, 1)
		}
	}
	borrow := func(k, limit int) {
		j := &jobs[k%len(jobs)]
		j.borrowed = true
		pos, ends, o := positions[jobStart(k)], p.endsFrom(jobStart(k)), jobOpts(k)
		go func() {
			b := newLZWEncoder(e.data, e.minCodeSize, e.maxDict)
			b.prefix = e.prefix
			b.encodeBlock(pos, 0, nil, true, o, &j.result, ends, limit)
			b.release()
			w.release()
			j.done <- struct{}{}
		}()
	}

	var inline scanResult
	// started is the first job neither scanned here nor handed out.
	started := 0
	for k := range total {
		if err := ctx.Err(); err != nil {
			for i := range jobs {
				if jobs[i].borrowed {
					<-jobs[i].done
				}
			}
			return nil, err
		}
		start := jobStart(k)
		pos := positions[start]
		started = max(started, k+1)
		if w != nil {
			// The slot the last job handed out reuses was resolved before this one.
			for ; started < min(total, k+len(jobs)) && w.tryAcquire(); started++ {
				borrow(started, tokenLimit)
			}
		}
		r := &inline
		if w != nil && jobs[k%len(jobs)].borrowed {
			j := &jobs[k%len(jobs)]
			j.borrowed = false
			<-j.done
			r = &j.result
		}
		if r == &inline || !r.covers(tokenLimit) {
			e.encodeBlock(pos, 0, nil, true, jobOpts(k), &inline, p.endsFrom(start), tokenLimit)
			r = &inline
		}
		resolve(best, start, r, tokenLimit)
		tokenLimit = max(tokenLimit, 2*best[start].tokens)
		if opts.Progress != nil {
			opts.Progress(n-pos, n)
		}
	}
	return best, nil
}

// optimizeAndMerge sweeps for the best split points, refines them if opts asks for it, then
// encodes the data in one forward pass. Idle workers are borrowed from w when it is
// non-nil, and none is still running when it returns.
func (e *lzwEncoder) optimizeAndMerge(ctx context.Context, opts Options, w *Workers) (*BitStream, error) {
	n := len(e.data)
	alignment := resolveAlignment(opts.Alignment, opts.AlignmentPositions, n)

	// steps are the distances between positions of the sweeps that refine.
	var steps []int
	if opts.Refine {
		for step := alignment; step > 1; {
			step = (step + refineDivisor - 1) / refineDivisor
			steps = append(steps, step)
		}
	}

	// The first sweep takes about as long as the others together, so it is half the
	// progress and they share the rest.
	sweepOpts := opts
	report := func(before, parts int) {
		if opts.Progress != nil && len(steps) > 0 {
			sweepOpts.Progress = func(done, total int) {
				opts.Progress((before*total+parts*done)/(2*len(steps)), total)
			}
		}
	}

	report(0, len(steps))
	p := &sweepPlan{positions: e.sweepPositions(ctx, alignment)}
	best, err := e.sweep(ctx, p, sweepOpts, w)
	if err != nil {
		return nil, err
	}
	for i, step := range steps {
		report(len(steps)+i, 1)
		p = p.refine(best, step, opts)
		if best, err = e.sweep(ctx, p, sweepOpts, w); err != nil {
			return nil, err
		}
	}
	positions := p.positions
	starts := len(positions) - 1

	bs := &BitStream{}

	if opts.StartWithClearCode {
		clearCode := 1 << e.minCodeSize
		codeSize := e.minCodeSize + 1
		bs.AppendCode(uint(clearCode), codeSize)
	}

	blockOpts := opts
	blockOpts.StartWithClearCode = false

	for i := 0; i < starts; i = best[i].end {
		pos := positions[i]
		length := positions[best[i].end] - pos
		isFinal := best[i].end == starts
		// Where the sweep chose greedy for this block (nongreedy == 0), encode it
		// greedily so it matches the DP's cost estimate.
		encOpts := blockOpts
		if opts.SmartGreedy && opts.NonGreedy && best[i].nongreedy == 0 {
			encOpts.NonGreedy = false
		}
		e.encodeBlock(pos, length, bs, isFinal, encOpts, nil, nil, 0)
	}

	return bs, nil
}
