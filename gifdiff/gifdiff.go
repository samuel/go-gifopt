// Package gifdiff compares two GIFs on what they render over time rather than on how
// they are structured. Each GIF is composited to a sequence of canvases, and
// consecutive identical canvases are coalesced into one state whose duration is the sum
// of their delays.
//
// Two GIFs are visually equal when their coalesced states hold the same canvases in
// the same order for the same durations, regardless of frame count, frame bounds,
// palettes or disposal methods. This makes it suitable for checking an optimizer that
// merges frames.
package gifdiff

import (
	"fmt"
	"image"
	"image/gif"
	"iter"

	"samuelks.com/gifopt/internal/gifcanvas"
)

// State is one visually distinct step of an animation: a fully composited
// canvas together with how long it is displayed.
type State struct {
	// Canvas is the composited image a viewer sees during this state.
	Canvas *image.RGBA
	// Delay is how long the state is displayed, in hundredths of a second,
	// summed over every source frame coalesced into it.
	Delay int
	// BrowserDelay is how long browsers display the state. It is longer than Delay
	// when a source frame has a delay of 0 or 1, which browsers play as 10.
	BrowserDelay int
	// Frames are the indices of the source frames coalesced into this state.
	Frames []int
}

// Render composites g and returns its visually distinct states in order.
// Consecutive frames that render to identical canvases are coalesced.
//
// It holds a full canvas per state. Compare does not, so prefer it for large GIFs.
func Render(g *gif.GIF) []State {
	w, h := gifcanvas.Size(g)
	var all []State
	for s := range states(g, image.Rect(0, 0, w, h)) {
		s.Canvas = (&gifcanvas.Canvas{RGBA: s.Canvas}).Clone().RGBA
		all = append(all, s)
	}
	return all
}

// states yields the visually distinct states of g, rendered over bounds. Every state
// has the same Canvas, which is overwritten by the next one.
func states(g *gif.GIF, bounds image.Rectangle) iter.Seq[State] {
	return func(yield func(State) bool) {
		// shown is the canvas of the state being built, which ends at the first frame
		// that renders differently.
		var shown *gifcanvas.Canvas
		var s State
		for i, c := range gifcanvas.Frames(g, bounds) {
			delay := 0
			if i < len(g.Delay) {
				delay = g.Delay[i]
			}
			if shown == nil || !shown.Equal(c) {
				if shown == nil {
					shown = c.Clone()
				} else {
					if !yield(s) {
						return
					}
					shown.CopyFrom(c)
				}
				s = State{Canvas: shown.RGBA}
			}
			s.Delay += delay
			s.BrowserDelay += gifcanvas.BrowserDelay(delay)
			s.Frames = append(s.Frames, i)
		}
		if shown != nil {
			yield(s)
		}
	}
}

// Duration returns the total playing time of one loop of the animation, in
// hundredths of a second.
func Duration(g *gif.GIF) int {
	total := 0
	for _, d := range g.Delay {
		total += d
	}
	return total
}

// StateDiff describes a difference at one step of the animation.
type StateDiff struct {
	// Index is the position in the coalesced state sequence.
	Index int
	// DiffPixels is the number of differing pixels, or 0 when only the
	// duration differs.
	DiffPixels int
	// MaxDelta is the largest per-channel difference across the state's pixels. It
	// separates a state that is slightly the wrong shade from one showing the wrong
	// thing.
	MaxDelta int
	// DelayA and DelayB are the durations of the state in each GIF.
	DelayA, DelayB int
	// BrowserDelayA and BrowserDelayB are how long browsers show the state.
	BrowserDelayA, BrowserDelayB int
	// FramesA and FramesB are the source frame indices behind each state.
	FramesA, FramesB []int
}

// TimingDiffers reports whether the state is shown for a different time in each GIF,
// either as stored or as browsers play it.
func (d StateDiff) TimingDiffers() bool {
	return d.DelayA != d.DelayB || d.BrowserDelayA != d.BrowserDelayB
}

// timing describes how long the state is shown in each GIF.
func (d StateDiff) timing() string {
	if d.DelayA == d.DelayB && d.BrowserDelayA != d.BrowserDelayB {
		return fmt.Sprintf("shown for %dcs vs %dcs in browsers", d.BrowserDelayA, d.BrowserDelayB)
	}
	return fmt.Sprintf("shown for %dcs vs %dcs", d.DelayA, d.DelayB)
}

// Result is the outcome of comparing two GIFs.
type Result struct {
	// SizeA and SizeB are the logical screen dimensions.
	SizeA, SizeB image.Point
	// StatesA and StatesB are the number of visually distinct states.
	StatesA, StatesB int
	// FramesA and FramesB are the raw frame counts.
	FramesA, FramesB int
	// DurationA and DurationB are the total playing times, in hundredths of a
	// second.
	DurationA, DurationB int
	// LoopCountA and LoopCountB are the GIF loop counts.
	LoopCountA, LoopCountB int
	// Diffs holds the per-state differences, in state order.
	Diffs []StateDiff
}

// HasVisualDiff reports whether the two GIFs render differently. Canvas size, state
// count, per-state pixels and per-state duration are visual; raw frame count,
// per-frame delay and loop count are not.
func (r Result) HasVisualDiff() bool {
	return r.SizeA != r.SizeB || r.StatesA != r.StatesB || len(r.Diffs) > 0
}

// MaxDelta returns the largest per-channel difference in any state.
func (r Result) MaxDelta() int {
	worst := 0
	for _, d := range r.Diffs {
		worst = max(worst, d.MaxDelta)
	}
	return worst
}

// Beyond returns r without the states that are shown for the same time in both GIFs and
// have no pixel off by more than tol per channel. The result has a visual difference if
// the GIFs differ in more than that.
func (r Result) Beyond(tol int) Result {
	var diffs []StateDiff
	for _, d := range r.Diffs {
		if d.TimingDiffers() || d.MaxDelta > tol {
			diffs = append(diffs, d)
		}
	}
	r.Diffs = diffs
	return r
}

// VisualMessages returns one human-readable line per visual difference.
func (r Result) VisualMessages() []string {
	var msgs []string
	if r.SizeA != r.SizeB {
		msgs = append(msgs, fmt.Sprintf("canvas size %dx%d vs %dx%d",
			r.SizeA.X, r.SizeA.Y, r.SizeB.X, r.SizeB.Y))
	}
	if r.StatesA != r.StatesB {
		msgs = append(msgs, fmt.Sprintf("visually distinct states %d vs %d",
			r.StatesA, r.StatesB))
	}
	for _, d := range r.Diffs {
		switch {
		case d.DiffPixels > 0 && d.TimingDiffers():
			msgs = append(msgs, fmt.Sprintf(
				"state %d: %d differing pixel(s), up to %d per channel, %s (source frames %v vs %v)",
				d.Index, d.DiffPixels, d.MaxDelta, d.timing(), d.FramesA, d.FramesB))
		case d.DiffPixels > 0:
			msgs = append(msgs, fmt.Sprintf(
				"state %d: %d differing pixel(s), up to %d per channel (source frames %v vs %v)",
				d.Index, d.DiffPixels, d.MaxDelta, d.FramesA, d.FramesB))
		default:
			msgs = append(msgs, fmt.Sprintf(
				"state %d: %s (source frames %v vs %v)",
				d.Index, d.timing(), d.FramesA, d.FramesB))
		}
	}
	return msgs
}

// InfoMessages returns one line per non-visual difference: structural changes
// that do not alter what a viewer sees.
func (r Result) InfoMessages() []string {
	var msgs []string
	if r.FramesA != r.FramesB {
		msgs = append(msgs, fmt.Sprintf("frame count %d vs %d (%d visually distinct state(s))",
			r.FramesA, r.FramesB, r.StatesA))
	}
	if r.LoopCountA != r.LoopCountB {
		msgs = append(msgs, fmt.Sprintf("loop count %d vs %d", r.LoopCountA, r.LoopCountB))
	}
	return msgs
}

// Compare renders both GIFs and reports their differences. It renders them side by side,
// so its memory use does not depend on how many frames they have.
func Compare(a, b *gif.GIF) Result {
	wA, hA := gifcanvas.Size(a)
	wB, hB := gifcanvas.Size(b)

	res := Result{
		SizeA:      image.Point{X: wA, Y: hA},
		SizeB:      image.Point{X: wB, Y: hB},
		FramesA:    len(a.Image),
		FramesB:    len(b.Image),
		DurationA:  Duration(a),
		DurationB:  Duration(b),
		LoopCountA: a.LoopCount,
		LoopCountB: b.LoopCount,
	}

	boundsA, boundsB := image.Rect(0, 0, wA, hA), image.Rect(0, 0, wB, hB)
	if boundsA == boundsB {
		// Anything neither GIF paints is the same in both. With different sizes the
		// whole canvases are needed, since pixels only one of them has count as differing.
		painted := gifcanvas.Bounds(a).Union(gifcanvas.Bounds(b)).Intersect(boundsA)
		boundsA, boundsB = painted, painted
	}
	nextA, stopA := iter.Pull(states(a, boundsA))
	defer stopA()
	nextB, stopB := iter.Pull(states(b, boundsB))
	defer stopB()

	for i := 0; ; i++ {
		sa, okA := nextA()
		sb, okB := nextB()
		if okA {
			res.StatesA++
		}
		if okB {
			res.StatesB++
		}
		if !okA && !okB {
			return res
		}
		if !okA || !okB {
			continue // only counting; reported through StatesA and StatesB
		}

		ca := &gifcanvas.Canvas{RGBA: sa.Canvas}
		cb := &gifcanvas.Canvas{RGBA: sb.Canvas}
		diffPx := ca.CountDiff(cb)
		if diffPx == 0 && sa.Delay == sb.Delay && sa.BrowserDelay == sb.BrowserDelay {
			continue
		}
		res.Diffs = append(res.Diffs, StateDiff{
			Index:         i,
			DiffPixels:    diffPx,
			MaxDelta:      ca.MaxChannelDiff(cb),
			DelayA:        sa.Delay,
			DelayB:        sb.Delay,
			BrowserDelayA: sa.BrowserDelay,
			BrowserDelayB: sb.BrowserDelay,
			FramesA:       sa.Frames,
			FramesB:       sb.Frames,
		})
	}
}
