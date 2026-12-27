// Package target finds lossy settings that make a GIF fit in a number of bytes.
package target

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"math"
	"slices"

	"samuelks.com/gifopt/frames"
	"samuelks.com/gifopt/gifenc"
	"samuelks.com/gifopt/internal/gifcanvas"
)

// ErrTargetSize is returned, wrapped, if no settings that are tried make a GIF small enough.
var ErrTargetSize = errors.New("cannot reach the target size")

const (
	// minColors is how few colors are used. Below that, scaling down looks better.
	minColors = 32
	// maxShrink is how many times smaller the width and height can get.
	maxShrink = 10
	// closeEnough is the share of the target a result has to use for the search to stop.
	closeEnough = 0.97
	// maxGain is how much smaller than an estimate the real size could be, as a share of it.
	maxGain = 0.02
	// maxTries limits how many settings each part of the search tries.
	maxTries = 12
)

// Search returns cfg, changed as little as needed for g to have at most target bytes once
// optimized with it and encoded with enc. g stays as it is.
//
// It first reduces the number of colors, and if that is not enough, scales the GIF down. That looks
// better than doing only one of them, and adding a color tolerance gains nothing.
func Search(ctx context.Context, g *gif.GIF, target int, cfg frames.Config, enc gifenc.Options) (frames.Config, error) {
	if target <= 0 {
		return cfg, fmt.Errorf("target size of %d bytes, want 1 or more", target)
	}
	lzw := gifenc.DefaultLZWOptions()
	if enc.LZW != nil {
		lzw = *enc.LZW
	}
	lzw.Progress = nil // It is for the result, not for each try.
	estimate := lzw
	estimate.Alignment, estimate.AlignmentPositions = 0, 16
	estimate.Refine, estimate.NonGreedy, estimate.SmartGreedy = false, false, false
	s := &searcher{ctx: ctx, g: g, target: target, concurrency: enc.Concurrency, lzw: lzw, estimate: estimate}
	found, err := s.checked(cfg)
	if err != nil {
		return cfg, err
	}
	return found, nil
}

// Fits reports whether a file of size bytes needs no Search with cfg, because it is small enough and
// can be used as it is if optimizing makes it larger.
func Fits(size, target int, cfg frames.Config) bool {
	return size <= target && cfg.LossyCrop == image.Rectangle{} && cfg.LossyMaxWidth == 0 && cfg.LossyMaxHeight == 0
}

type searcher struct {
	ctx         context.Context //nolint:containedctx // It lives for one call of Search.
	g           *gif.GIF
	target      int
	concurrency int
	// lzw is what the result will be encoded with. estimate is faster, and hardly larger.
	lzw, estimate gifenc.LZWOptions
	// exact means not to use estimate.
	exact bool
}

// checked is search, with the result checked against the exact size.
func (s *searcher) checked(cfg frames.Config) (frames.Config, error) {
	found, err := s.search(cfg)
	if err != nil {
		return cfg, err
	}
	g, err := s.optimized(found)
	if err != nil {
		return cfg, err
	}
	size, err := s.encodedSize(g, s.lzw)
	if err != nil {
		return cfg, err
	}
	if size > s.target {
		// The estimates were too low, so do without.
		s.exact = true
		return s.search(cfg)
	}
	return found, nil
}

// search returns cfg, changed until g seems to fit.
func (s *searcher) search(cfg frames.Config) (frames.Config, error) {
	size, err := s.try(cfg)
	if err != nil || size <= s.target {
		return cfg, err
	}

	colors := cfg.LossyMaxColors
	if colors == 0 {
		colors = 256
	}
	withColors := func(n int) frames.Config {
		c := cfg
		c.LossyMaxColors = n
		return c
	}
	fewest := min(colors, minColors)
	if fewest < colors {
		smallest, err := s.try(withColors(fewest))
		if err != nil {
			return cfg, err
		}
		if smallest <= s.target {
			n, _, err := s.between(fewest, colors, smallest, size, withColors)
			return withColors(n), err
		}
		cfg, size = withColors(fewest), smallest
	}

	screen, err := s.screen(cfg)
	if err != nil {
		return cfg, err
	}
	length := max(screen.X, screen.Y)
	withLength := func(n int) frames.Config {
		c := cfg
		if screen.X >= screen.Y {
			c.LossyMaxWidth = n
		} else {
			c.LossyMaxHeight = n
		}
		return c
	}
	shortest := max(length/maxShrink, 1)
	smallest := size
	if shortest < length {
		if smallest, err = s.try(withLength(shortest)); err != nil {
			return cfg, err
		}
	}
	if smallest > s.target {
		return cfg, fmt.Errorf("%w of %d bytes, only about %d", ErrTargetSize, s.target, min(size, smallest))
	}
	n, size, err := s.between(shortest, length, smallest, size, withLength)
	if err != nil {
		return cfg, err
	}
	cfg = withLength(n)

	// Scaling down at all can save a lot at once, which leaves room for more colors.
	if fewest == colors || s.isClose(size) {
		return cfg, nil
	}
	largest, err := s.try(withColors(colors))
	if err != nil {
		return cfg, err
	}
	if largest <= s.target {
		return withColors(colors), nil
	}
	n, _, err = s.between(fewest, colors, size, largest, withColors)
	return withColors(n), err
}

// isClose reports whether size, which fits, is so close to the target that a better result is not
// worth more tries.
func (s *searcher) isClose(size int) bool {
	return float64(size) >= closeEnough*float64(s.target)
}

// between returns the largest n it finds for which with(n) fits, and its size. It starts from low,
// which fits, and high, which doesn't. lowSize and highSize are their sizes.
func (s *searcher) between(low, high, lowSize, highSize int, with func(n int) frames.Config) (n, size int, err error) {
	aim := math.Log(float64(s.target) * (1 + closeEnough) / 2)
	for i := range maxTries {
		if high-low < 2 || s.isClose(lowSize) {
			break
		}
		// Sizes are roughly a power of n. Guess from that, but halve the range at times, in case
		// they are not.
		share := 0.5
		if a, b := math.Log(float64(lowSize)), math.Log(float64(highSize)); i%3 != 2 && b > a {
			share = (aim - a) / (b - a)
		}
		n := int(math.Round(float64(low) * math.Pow(float64(high)/float64(low), share)))
		n = min(max(n, low+1), high-1)
		size, err := s.try(with(n))
		if err != nil {
			return 0, 0, err
		}
		if size <= s.target {
			low, lowSize = n, size
		} else {
			high, highSize = n, size
		}
	}
	return low, lowSize, nil
}

// screen returns the size of the screen after the changes in cfg.
func (s *searcher) screen(cfg frames.Config) (image.Point, error) {
	// One pixel is enough to find out.
	g := &gif.GIF{
		Image: []*image.Paletted{image.NewPaletted(image.Rect(0, 0, 1, 1), color.Palette{color.Black})},
		Delay: []int{0},
	}
	g.Config.Width, g.Config.Height = gifcanvas.Size(s.g)
	err := frames.Reference(s.ctx, g, frames.Config{
		LossyCrop:      cfg.LossyCrop,
		LossyMaxWidth:  cfg.LossyMaxWidth,
		LossyMaxHeight: cfg.LossyMaxHeight,
	})
	return image.Pt(g.Config.Width, g.Config.Height), err
}

// try returns about how many bytes g takes with cfg. It is exact when that decides whether g fits.
func (s *searcher) try(cfg frames.Config) (int, error) {
	g, err := s.optimized(cfg)
	if err != nil {
		return 0, err
	}
	if s.exact {
		return s.encodedSize(g, s.lzw)
	}
	size, err := s.encodedSize(g, s.estimate)
	if err != nil {
		return 0, err
	}
	if size > s.target && float64(size)*(1-maxGain) <= float64(s.target) {
		return s.encodedSize(g, s.lzw)
	}
	return size, nil
}

func (s *searcher) optimized(cfg frames.Config) (*gif.GIF, error) {
	g := clone(s.g)
	return g, frames.Optimize(s.ctx, g, cfg)
}

func (s *searcher) encodedSize(g *gif.GIF, lzw gifenc.LZWOptions) (int, error) {
	var n counter
	err := gifenc.EncodeAll(s.ctx, &n, g, &gifenc.Options{LZW: &lzw, Concurrency: s.concurrency})
	return int(n), err
}

// counter is a writer that counts bytes.
type counter int

func (c *counter) Write(p []byte) (int, error) {
	*c += counter(len(p))
	return len(p), nil
}

// clone returns a copy of g that frames.Optimize can change.
func clone(g *gif.GIF) *gif.GIF {
	c := *g
	c.Image = make([]*image.Paletted, len(g.Image))
	for i, im := range g.Image {
		if im == nil {
			continue // Optimize reports it.
		}
		out := *im
		out.Pix = slices.Clone(im.Pix)
		out.Palette = slices.Clone(im.Palette)
		c.Image[i] = &out
	}
	c.Delay = slices.Clone(g.Delay)
	c.Disposal = slices.Clone(g.Disposal)
	if pal, ok := g.Config.ColorModel.(color.Palette); ok {
		c.Config.ColorModel = slices.Clone(pal)
	}
	return &c
}
