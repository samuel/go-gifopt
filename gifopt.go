// Package gifopt makes GIFs smaller without changing what they look like.
//
// Optimize does everything in one call. It runs two steps that can also be used
// separately: package frames rebuilds the frames so each stores only what changed,
// and package gifenc encodes the result with better LZW compression than a standard
// encoder.
package gifopt

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/gif"
	"io"

	"samuelks.com/gifopt/frames"
	"samuelks.com/gifopt/gifenc"
	"samuelks.com/gifopt/internal/gifcanvas"
	"samuelks.com/gifopt/internal/gifdecode"
	"samuelks.com/gifopt/internal/giflimit"
	"samuelks.com/gifopt/internal/target"
)

// Level trades encoding time for size. Every level is lossless.
//
// What varies is how many candidate block starts the LZW search sweeps per frame, and
// whether it uses non-greedy matching. Measured over the corpus against
// LevelThorough: LevelBalanced costs 0.24% for 11x less time, and LevelFast costs 0.94%
// for 40x less, and at most 1.6% on any file.
type Level int

const (
	// LevelDefault is LevelBalanced.
	LevelDefault Level = iota
	// LevelFast is the least search that still compresses sensibly.
	LevelFast
	// LevelBalanced is the knee of the time/size curve, and gifenc's defaults.
	LevelBalanced
	// LevelThorough takes much longer for the last fraction of a percent.
	LevelThorough
)

// Options controls Optimize. The zero value is lossless and uses LevelBalanced.
type Options struct {
	Level Level

	// The settings whose names begin with Lossy are the only ones that change what a viewer
	// sees. They are off by default and never part of a Level; see frames.Config for what
	// each permits.
	LossyCrop                  image.Rectangle
	LossyMaxWidth              int
	LossyMaxHeight             int
	LossyMaxColors             int
	LossyDropFrames            int
	LossyColorTolerance        int
	LossyTransparencyTolerance int
	LossyForceTransparentColor bool

	// LossyTargetSize makes the result have at most this many bytes, if not 0. If it is too
	// large with the other settings, Optimize reduces LossyMaxColors, down to 32, and if that
	// is not enough, LossyMaxWidth or LossyMaxHeight, down to a tenth of the size. It aims for
	// just under the target, and returns ErrTargetSize if it can't reach it. Dropping frames is
	// left to you.
	//
	// It takes about 3 to 12 times as long, because it tries several settings. Use FitTarget to
	// find out which it chooses.
	LossyTargetSize int

	// MaxPixels makes Optimize return ErrTooManyPixels for a GIF with more pixels than
	// this, counted over all its frames or, when larger, as the area they span. 0 means
	// no limit.
	//
	// Set it for files from people you don't trust: a file of a few kilobytes can take
	// gigabytes to decode. Optimize checks it before decoding. It does not limit the
	// size of the file itself; use io.LimitReader or similar for that.
	MaxPixels int

	// Concurrency is the number of goroutines used in each step.
	// 0 or negative defaults to runtime.NumCPU().
	Concurrency int

	// Progress is an optional callback invoked while encoding.
	Progress func(gifenc.Progress)
}

// ErrTooManyPixels is returned, wrapped, for a GIF over Options.MaxPixels.
var ErrTooManyPixels = giflimit.ErrTooManyPixels

// ErrTargetSize is returned, wrapped, if a GIF can't be made to fit in Options.LossyTargetSize.
var ErrTargetSize = target.ErrTargetSize

// FitTarget returns o with the settings that make g fit in o.LossyTargetSize, which is then 0. g is
// not changed. If LossyTargetSize is 0 already, it returns o as it is.
func (o Options) FitTarget(ctx context.Context, g *gif.GIF) (Options, error) {
	if o.LossyTargetSize == 0 {
		return o, nil
	}
	encOpts, err := o.EncoderOptions()
	if err != nil {
		return o, err
	}
	cfg, err := target.Search(ctx, g, o.LossyTargetSize, o.FramesConfig(), encOpts)
	if err != nil {
		return o, fmt.Errorf("gifopt: %w", err)
	}
	o.LossyMaxColors, o.LossyMaxWidth, o.LossyMaxHeight = cfg.LossyMaxColors, cfg.LossyMaxWidth, cfg.LossyMaxHeight
	o.LossyTargetSize = 0
	return o, nil
}

// FramesConfig returns the frame optimization settings Optimize uses, before it changes any to
// reach LossyTargetSize.
func (o Options) FramesConfig() frames.Config {
	return frames.Config{
		LossyCrop:                  o.LossyCrop,
		LossyMaxWidth:              o.LossyMaxWidth,
		LossyMaxHeight:             o.LossyMaxHeight,
		LossyMaxColors:             o.LossyMaxColors,
		LossyDropFrames:            o.LossyDropFrames,
		LossyColorTolerance:        o.LossyColorTolerance,
		LossyTransparencyTolerance: o.LossyTransparencyTolerance,
		LossyForceTransparentColor: o.LossyForceTransparentColor,
		MaxPixels:                  o.MaxPixels,
		Concurrency:                o.Concurrency,
	}
}

// EncoderOptions returns the encoder settings Optimize uses. It fails on an unknown
// Level.
func (o Options) EncoderOptions() (gifenc.Options, error) {
	lzw := gifenc.DefaultLZWOptions()
	switch o.Level {
	case LevelDefault, LevelBalanced:
	case LevelFast:
		lzw = withSearch(lzw, 16, false)
	case LevelThorough:
		lzw = withSearch(lzw, 2048, true)
	default:
		return gifenc.Options{}, fmt.Errorf("gifopt: unknown level %d, want %d to %d",
			o.Level, LevelDefault, LevelThorough)
	}
	return gifenc.Options{
		LZW:         &lzw,
		Concurrency: o.Concurrency,
		Progress:    o.Progress,
	}, nil
}

// withSearch returns opts with the given search breadth, turning NonGreedy and
// SmartGreedy on or off together: non-greedy alone can compress worse than plain
// greedy, and turning the pair off is three times faster for about 0.3% in size.
func withSearch(opts gifenc.LZWOptions, positions int, nonGreedy bool) gifenc.LZWOptions {
	opts.AlignmentPositions = positions
	opts.NonGreedy = nonGreedy
	opts.SmartGreedy = nonGreedy
	return opts
}

// Optimize decodes a GIF from r and writes a smaller one that renders the same to w.
// If the result would not be smaller, it writes the input unchanged, unless the Lossy settings
// changed the width or height. A nil opts uses the defaults.
//
// It reads r to the end and holds both files in memory.
//
// If ctx is done before the result is ready, Optimize returns ctx.Err() without writing
// anything. ctx does not interrupt reading r or decoding.
func Optimize(ctx context.Context, w io.Writer, r io.Reader, opts *Options) error {
	in, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("gifopt: reading: %w", err)
	}
	var o Options
	if opts != nil {
		o = *opts
	}
	g, err := gifdecode.Decode(in, o.MaxPixels)
	if err != nil {
		return fmt.Errorf("gifopt: decoding: %w", err)
	}
	if target.Fits(len(in), o.LossyTargetSize, o.FramesConfig()) {
		o.LossyTargetSize = 0
	}
	width, height := gifcanvas.Size(g)
	var out bytes.Buffer
	if err := OptimizeGIF(ctx, &out, g, &o); err != nil {
		return err
	}
	result := out.Bytes()
	if w, h := gifcanvas.Size(g); w == width && h == height && len(result) >= len(in) {
		result = in
	}
	_, err = w.Write(result)
	return err
}

// OptimizeGIF is Optimize for a GIF that is already decoded. It rewrites g's frames
// in place, and writes the result whatever its size.
//
// Prefer Optimize for a file. gif.DecodeAll gives a frame that has no graphic control
// extension the disposal method of the frame before it, which Optimize corrects and
// OptimizeGIF cannot detect.
//
// If ctx is done first, it returns ctx.Err(), and may have written part of the GIF.
func OptimizeGIF(ctx context.Context, w io.Writer, g *gif.GIF, opts *Options) error {
	var o Options
	if opts != nil {
		o = *opts
	}
	o, err := o.FitTarget(ctx, g)
	if err != nil {
		return err
	}
	encOpts, err := o.EncoderOptions()
	if err != nil {
		return err
	}
	if err := frames.Optimize(ctx, g, o.FramesConfig()); err != nil {
		return err
	}
	return gifenc.EncodeAll(ctx, w, g, &encOpts)
}
