// Package gifoptflag defines command-line flags for gifopt.Options, so that programs
// that write GIFs can offer the same ones as the gifopt command.
//
//	flags := gifoptflag.Register(flag.CommandLine)
//	flag.Parse()
//	opts, err := flags.Options()
package gifoptflag

import (
	"errors"
	"flag"
	"fmt"
	"image"
	"math"
	"strconv"
	"strings"

	"samuelks.com/gifopt"
)

// Flags holds the values of registered flags.
type Flags struct {
	opts gifopt.Options
}

// Register adds flags to fs: -O, -concurrency, and one beginning with -lossy- for each
// setting that changes what a viewer sees. Without any flags, the settings are the
// library's defaults. Call Options on the result after parsing fs.
//
// There is no flag for Options.MaxPixels, because what it should limit depends on the
// program.
func Register(fs *flag.FlagSet) *Flags {
	f := &Flags{opts: gifopt.Options{Level: gifopt.LevelBalanced}}
	fs.Var((*levelFlag)(&f.opts.Level), "O",
		"optimization `level`: 1=fast, 2=balanced, 3=thorough. All are lossless. "+
			"Compared to level 3, output is typically about 0.07% larger at level 2 (3x faster) "+
			"and 1% larger at level 1 (10x faster)")
	fs.IntVar(&f.opts.Concurrency, "concurrency", 0,
		"number of parallel workers (0 = one per CPU, 1 = sequential)")
	fs.BoolVar(&f.opts.LossyForceTransparentColor, "lossy-force-transparent", false,
		"LOSSY: when a frame uses all 256 palette entries, free one for transparency by remapping the least-used color to the nearest other color")
	fs.Var((*cropFlag)(&f.opts.LossyCrop), "lossy-crop",
		"LOSSY: keep only the part of the screen given as `X,Y+WxH`, such as 10,20+300x200. "+
			"What reaches past the edges is ignored")
	fs.IntVar(&f.opts.LossyMaxWidth, "lossy-max-width", 0,
		"LOSSY: scale down to at most this width, keeping the proportions (0=off). Applies after -lossy-crop")
	fs.IntVar(&f.opts.LossyMaxHeight, "lossy-max-height", 0,
		"LOSSY: scale down to at most this height, keeping the proportions (0=off). Applies after -lossy-crop")
	fs.IntVar(&f.opts.LossyMaxColors, "lossy-max-colors", 0,
		"LOSSY: reduce the whole animation to at most this many colors, 2 to 256, counting transparency as one (0=off). "+
			"128 is hard to notice on most GIFs, 32 shows bands in smooth areas. Works with the tolerances")
	fs.BoolVar(&f.opts.LossyDither, "lossy-dither", false,
		"LOSSY: with -lossy-max-colors or -lossy-target-size, mix colors in a fine pattern to hide the bands "+
			"that few colors leave in smooth areas. Makes files somewhat larger")
	fs.IntVar(&f.opts.LossyDropFrames, "lossy-drop-frames", 0,
		"LOSSY: drop one of every this many frames, 2 or more, and show the one before it for longer (0=off). "+
			"2 halves the frame rate, 4 is much less noticeable")
	fs.IntVar(&f.opts.LossyColorTolerance, "lossy-color-tolerance", 0,
		"LOSSY: draw a pixel in another palette color within this many steps per channel of the right one where that "+
			"compresses better (0=off). Implies -lossy-transparency-tolerance of at least the same value. "+
			"8 is hard to notice, 16 loses fine detail")
	fs.IntVar(&f.opts.LossyTransparencyTolerance, "lossy-transparency-tolerance", 0,
		"LOSSY: leave a pixel unpainted when the canvas already shows a color within this many steps per channel (0=off). "+
			"Mainly helps GIFs made from video: 4 is hard to notice, 8 saves much more but is visible side by side")
	fs.Var((*sizeFlag)(&f.opts.LossyTargetSize), "lossy-target-size",
		"LOSSY: fit the result in this many `bytes`, such as 500000, 500K (1024 bytes each) or 1.5M. "+
			"Reduces colors first, down to 32, and then scales down. Works with the other settings, "+
			"takes about 3 to 12 times as long, and fails if the result can't get that small")
	return f
}

// Options returns the settings the flags ask for. It returns an error for flags that do not
// work together. Some values are only checked when optimizing, such as the number of colors.
func (f *Flags) Options() (gifopt.Options, error) {
	if f.opts.LossyDither && f.opts.LossyMaxColors == 0 && f.opts.LossyTargetSize == 0 {
		return gifopt.Options{}, errors.New("-lossy-dither needs -lossy-max-colors or -lossy-target-size")
	}
	return f.opts, nil
}

// levelFlag is a flag.Value for a level. It does not accept 0, which means the default level
// in gifopt.Options but looks like no optimization.
type levelFlag gifopt.Level

func (l *levelFlag) String() string {
	return strconv.Itoa(int(*l))
}

func (l *levelFlag) Set(s string) error {
	v, err := strconv.Atoi(s)
	if err != nil || v < int(gifopt.LevelFast) || v > int(gifopt.LevelThorough) {
		return fmt.Errorf("want %d to %d", gifopt.LevelFast, gifopt.LevelThorough)
	}
	*l = levelFlag(v)
	return nil
}

// cropFlag is a flag.Value for a part of the screen, written as X,Y+WxH.
type cropFlag image.Rectangle

func (c *cropFlag) String() string {
	r := image.Rectangle(*c)
	if r == (image.Rectangle{}) {
		return ""
	}
	return fmt.Sprintf("%d,%d+%dx%d", r.Min.X, r.Min.Y, r.Dx(), r.Dy())
}

func (c *cropFlag) Set(s string) error {
	var x, y, w, h int
	// The rest catches anything after the height.
	var rest string
	if n, _ := fmt.Sscanf(s, "%d,%d+%dx%d%s", &x, &y, &w, &h, &rest); n != 4 {
		return errors.New("want X,Y+WxH, such as 10,20+300x200")
	}
	if x < 0 || y < 0 || w <= 0 || h <= 0 || x > maxCoordinate || y > maxCoordinate || w > maxCoordinate || h > maxCoordinate {
		return fmt.Errorf("want X and Y from 0 and W and H from 1, up to %d", maxCoordinate)
	}
	*c = cropFlag(image.Rect(x, y, x+w, y+h))
	return nil
}

// maxCoordinate is the largest width or height of a GIF.
const maxCoordinate = math.MaxUint16

// sizeFlag is a flag.Value for a number of bytes, with an optional K or M.
type sizeFlag int

func (f *sizeFlag) String() string {
	if *f == 0 {
		return ""
	}
	return strconv.Itoa(int(*f))
}

func (f *sizeFlag) Set(s string) error {
	number, unit := s, 1.0
	switch {
	case strings.HasSuffix(s, "K"), strings.HasSuffix(s, "k"):
		number, unit = s[:len(s)-1], 1<<10
	case strings.HasSuffix(s, "M"), strings.HasSuffix(s, "m"):
		number, unit = s[:len(s)-1], 1<<20
	}
	v, err := strconv.ParseFloat(number, 64)
	if err != nil || !(v*unit >= 1 && v*unit <= math.MaxInt32) {
		return errors.New("want a number of bytes, such as 500000, 500K or 1.5M")
	}
	*f = sizeFlag(v * unit)
	return nil
}
