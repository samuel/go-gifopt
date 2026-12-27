// Command gifopt makes GIF files smaller without changing what they look like,
// reporting how much frame optimization and LZW optimization each saved.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/gif"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"samuelks.com/gifopt/frames"
	"samuelks.com/gifopt/gifdiff"
	"samuelks.com/gifopt/gifenc"
	"samuelks.com/gifopt/gifoptflag"
	"samuelks.com/gifopt/internal/gifcanvas"
	"samuelks.com/gifopt/internal/gifdecode"
	"samuelks.com/gifopt/internal/target"
)

// reencodeOnlyLZW returns the settings for -reencode-only, the least search there is.
func reencodeOnlyLZW() gifenc.LZWOptions {
	opts := gifenc.DefaultLZWOptions()
	opts.AlignmentPositions = 1
	opts.Refine = false
	opts.NonGreedy = false
	opts.SmartGreedy = false
	return opts
}

// checkReencodeOnly returns an error if a flag was set that has no effect with
// -reencode-only.
func checkReencodeOnly(flags *flag.FlagSet) error {
	var names []string
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "O" || strings.HasPrefix(f.Name, "lossy-") || strings.HasPrefix(f.Name, "disable-") {
			names = append(names, "-"+f.Name)
		}
	})
	if len(names) == 0 {
		return nil
	}
	return fmt.Errorf("-reencode-only does not work with %s", strings.Join(names, ", "))
}

// resolvedConcurrency mirrors how frames.Optimize and gifenc.EncodeAll read the option.
func resolvedConcurrency(c int) int {
	if c <= 0 {
		return runtime.NumCPU()
	}
	return c
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes the command and returns its exit code: 0 for success, 1 if a file failed
// or the arguments make no sense, and 2 for a flag that does not parse.
func run(args []string, stdout, stderr io.Writer) int {
	opts, code := parseArgs(args, stderr)
	if opts == nil {
		return code
	}
	for _, inputPath := range opts.inputs {
		outPath := opts.output
		if outPath == "" {
			ext := filepath.Ext(inputPath)
			outPath = strings.TrimSuffix(inputPath, ext) + "_opt" + ext
		}
		if err := processFile(stdout, stderr, inputPath, outPath, opts.settings); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err) //nolint:errcheck // there is nowhere left to report to
			code = 1
		}
	}
	return code
}

// settings is how to process each file.
type settings struct {
	optimizeFrames bool
	frames         frames.Config
	lzw            gifenc.LZWOptions
	concurrency    int
	verify         bool
	targetSize     int // 0 for none
}

// options is a parsed command line.
type options struct {
	settings

	inputs []string
	output string // empty means a name derived from each input
}

// parseArgs returns nil options and an exit code if there is nothing to run, after
// writing the reason to stderr.
func parseArgs(args []string, stderr io.Writer) (*options, int) {
	flags := flag.NewFlagSet("gifopt", flag.ContinueOnError)
	flags.SetOutput(stderr)
	printf := func(format string, args ...any) {
		fmt.Fprintf(stderr, format, args...) //nolint:errcheck // there is nowhere left to report to
	}

	libFlags := gifoptflag.Register(flags)
	reencodeOnly := flags.Bool("reencode-only", false,
		"don't optimize frames and compress with the least search, as a baseline to compare to. "+
			"The -lzw-* flags still apply; -O, -lossy-* and -disable-* don't work with it")

	// Frame optimization flags
	disableCompressCheck := flags.Bool("disable-compress-check", false,
		"don't compress each transparency candidate to pick the smallest (faster, larger output)")
	disableTransparency := flags.Bool("disable-transparency", false,
		"don't make pixels that are unchanged from the previous frame transparent")
	disableDisposalSelection := flags.Bool("disable-disposal-selection", false,
		"don't try clearing or undoing the previous frame (DisposalBackground, DisposalPrevious) to save space; clears the animation needs are still used")

	maxPixels := flags.Int("max-pixels", 0,
		"refuse a GIF with more pixels than this, counted over all frames or as the area they span (0=no limit)")

	// LZW flags. The defaults are the library's, so running with no flags matches
	// what gifenc.EncodeAll would produce.
	defLZW := gifenc.DefaultLZWOptions()
	lzwAlignment := flags.Int("lzw-alignment", defLZW.Alignment,
		"block search granularity in bytes (0=use -lzw-alignment-positions; 1=every byte, smallest output "+
			"but much slower on large frames). Prefer -lzw-alignment-positions, which searches every frame "+
			"with the same effort")
	lzwAlignmentPositions := flags.Int("lzw-alignment-positions", defLZW.AlignmentPositions,
		"number of evenly spaced block starts to search per frame, regardless of frame size (0=library default). "+
			"Encoding time is roughly proportional to it")
	lzwRefine := flags.Bool("lzw-refine", defLZW.Refine,
		"search again around the block boundaries chosen, down to single bytes")
	lzwMaxDict := flags.Int("lzw-max-dict", defLZW.MaxDictionary,
		"clear the LZW dictionary when it reaches this size (0=4096, the GIF maximum)")
	lzwNonGreedy := flags.Bool("lzw-non-greedy", defLZW.NonGreedy,
		"use one-step lookahead matching, for smaller output at some cost in speed")
	lzwMinNonGreedyMatch := flags.Int("lzw-min-non-greedy-match", defLZW.MinNonGreedyMatch,
		"minimum match length considered for non-greedy search")
	lzwMinImprovement := flags.Int("lzw-min-improvement", defLZW.MinImprovement,
		"minimum extra bytes saved to accept a non-greedy match")
	lzwSplitRuns := flags.Bool("lzw-split-runs", defLZW.SplitRuns,
		"allow non-greedy matching to split long runs of the same byte")
	lzwSmartGreedy := flags.Bool("lzw-smart-greedy", defLZW.SmartGreedy,
		"also try greedy matching and keep the better result per block, so non-greedy matching can't do worse than greedy")
	lzwNoClearCode := flags.Bool("lzw-no-clear-code", !defLZW.StartWithClearCode,
		"omit the initial LZW clear code (not recommended; most decoders require it)")

	verify := flags.Bool("verify", false,
		"compare the result's rendering against the input and fail on any visual difference "+
			"(with a tolerance, on any pixel off by more than that). "+
			"The result is compared to the input after -lossy-crop, -lossy-max-width, -lossy-max-height, "+
			"-lossy-max-colors, -lossy-dither and -lossy-drop-frames, so it does not check what those do")

	output := flags.String("o", "", "output file (default: <input>_opt.gif; use - for stdout)")

	flags.Usage = func() {
		printf("Usage: gifopt [options] <input.gif> [...]\n\n")
		printf("Makes GIFs smaller without changing how they look, by optimizing frames\n")
		printf("and LZW compression.\n\n")
		printf("Start with -O. All levels are lossless. Only the -lossy-* flags change what\n")
		printf("a viewer sees, and they work with every level. The -lzw-* flags override the level.\n\n")
		printf("Options:\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, 0
		}
		return nil, 2
	}

	inputs := flags.Args()
	if len(inputs) == 0 {
		flags.Usage()
		return nil, 1
	}
	if len(inputs) > 1 && *output != "" {
		printf("error: -o may not be used with multiple input files\n")
		return nil, 1
	}

	libOpts, err := libFlags.Options()
	if err == nil && *reencodeOnly {
		err = checkReencodeOnly(flags)
	}
	if err != nil {
		printf("error: %v\n", err)
		return nil, 1
	}
	encOpts, err := libOpts.EncoderOptions()
	if err != nil {
		printf("error: %v\n", err)
		return nil, 1
	}
	animCfg, lzwOpts := libOpts.FramesConfig(), *encOpts.LZW
	if *reencodeOnly {
		lzwOpts = reencodeOnlyLZW()
	}

	// Explicitly set flags override the level or -reencode-only. Visit visits only
	// flags that were set.
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "disable-compress-check":
			animCfg.DisableFrameCompressibilityCheck = *disableCompressCheck
		case "disable-transparency":
			animCfg.DisableTransparencyBetweenFrames = *disableTransparency
		case "disable-disposal-selection":
			animCfg.DisableDisposalSelection = *disableDisposalSelection
		case "max-pixels":
			animCfg.MaxPixels = *maxPixels
		case "lzw-alignment":
			lzwOpts.Alignment = *lzwAlignment
		case "lzw-alignment-positions":
			lzwOpts.AlignmentPositions = *lzwAlignmentPositions
		case "lzw-refine":
			lzwOpts.Refine = *lzwRefine
		case "lzw-max-dict":
			lzwOpts.MaxDictionary = *lzwMaxDict
		case "lzw-non-greedy":
			lzwOpts.NonGreedy = *lzwNonGreedy
		case "lzw-min-non-greedy-match":
			lzwOpts.MinNonGreedyMatch = *lzwMinNonGreedyMatch
		case "lzw-min-improvement":
			lzwOpts.MinImprovement = *lzwMinImprovement
		case "lzw-split-runs":
			lzwOpts.SplitRuns = *lzwSplitRuns
		case "lzw-smart-greedy":
			lzwOpts.SmartGreedy = *lzwSmartGreedy
		case "lzw-no-clear-code":
			lzwOpts.StartWithClearCode = !*lzwNoClearCode
		}
	})

	return &options{
		inputs: inputs,
		output: *output,
		settings: settings{
			optimizeFrames: !*reencodeOnly,
			frames:         animCfg,
			lzw:            lzwOpts,
			concurrency:    libOpts.Concurrency,
			verify:         *verify,
			targetSize:     libOpts.LossyTargetSize,
		},
	}, 0
}

// processFile optimizes one file. It writes its report to stdout, or to stderr when
// outPath is "-" and the GIF itself goes to stdout.
func processFile(stdout, stderr io.Writer, inputPath, outPath string, cfg settings) error {
	ctx := context.Background()
	report := stdout
	if outPath == "-" {
		report = stderr
	}
	printf := func(format string, args ...any) {
		fmt.Fprintf(report, format, args...) //nolint:errcheck // failing to report must not stop the output being written
	}

	printf("Input:  %s\n", inputPath)

	inputData, err := os.ReadFile(inputPath)
	if err != nil {
		return fmt.Errorf("reading %s: %w", inputPath, err)
	}
	originalSize := len(inputData)

	g, err := gifdecode.Decode(inputData, cfg.frames.MaxPixels)
	if err != nil {
		return fmt.Errorf("decoding %s: %w", inputPath, err)
	}
	printf("        %s  |  %d frame(s)  |  %dx%d\n",
		fmtBytes(originalSize), len(g.Image), g.Config.Width, g.Config.Height)

	if cfg.targetSize != 0 && !target.Fits(originalSize, cfg.targetSize, cfg.frames) {
		found, err := target.Search(ctx, g, cfg.targetSize, cfg.frames, gifenc.Options{LZW: &cfg.lzw, Concurrency: cfg.concurrency})
		if err != nil {
			return fmt.Errorf("%s: %w", inputPath, err)
		}
		printf("\nSettings for %s:%s\n", fmtBytes(cfg.targetSize), changedFlags(cfg.frames, found))
		cfg.frames = found
	}

	// Decode a separate copy, since optimization modifies g in place.
	var reference *gif.GIF
	if cfg.verify {
		reference, err = gifdecode.Decode(inputData, cfg.frames.MaxPixels)
		if err != nil {
			return fmt.Errorf("decoding %s: %w", inputPath, err)
		}
	}

	width, height := gifcanvas.Size(g)
	against := ""
	if cfg.verify && cfg.optimizeFrames {
		if err := frames.Reference(ctx, reference, cfg.frames); err != nil {
			return err
		}
		var steps []string
		if r := cfg.frames.LossyCrop; r != (image.Rectangle{}) {
			steps = append(steps, fmt.Sprintf("cropped to %d,%d+%dx%d", r.Min.X, r.Min.Y, r.Dx(), r.Dy()))
		}
		if cfg.frames.LossyMaxWidth != 0 || cfg.frames.LossyMaxHeight != 0 {
			steps = append(steps, fmt.Sprintf("scaled to %dx%d", reference.Config.Width, reference.Config.Height))
		}
		if n := cfg.frames.LossyMaxColors; n != 0 {
			step := fmt.Sprintf("reduced to %d colors", n)
			if cfg.frames.LossyDither {
				step += " with dithering"
			}
			steps = append(steps, step)
		}
		if n := cfg.frames.LossyDropFrames; n != 0 {
			steps = append(steps, fmt.Sprintf("without one of every %d frames", n))
		}
		if len(steps) > 0 {
			against = ", compared to the input " + strings.Join(steps, " and ")
		}
	}

	printf("\n[1/2] Frame optimization\n")

	// Measure against the unoptimized frames written by the same encoder. The input
	// file's size reflects whatever encoder produced it.
	baselineSize, err := stdlibSize(g)
	if err != nil {
		return fmt.Errorf("encoding before frame optimization: %w", err)
	}

	if !cfg.optimizeFrames {
		printf("      Skipped; the frames are re-encoded as they came in\n")
	} else {
		framesBefore := len(g.Image)
		if err := frames.Optimize(ctx, g, cfg.frames); err != nil {
			return fmt.Errorf("frame optimization: %w", err)
		}
		framesAfter := len(g.Image)
		if dropped := framesBefore - framesAfter; dropped > 0 {
			reason := " as redundant"
			if cfg.frames.LossyDropFrames != 0 {
				reason = ""
			}
			printf("      Frames: %d → %d (%d dropped%s)\n", framesBefore, framesAfter, dropped, reason)
		} else {
			printf("      Frames: %d (none redundant)\n", framesAfter)
		}
		if resized(g, width, height) {
			printf("      Screen: %dx%d → %dx%d\n", width, height, g.Config.Width, g.Config.Height)
		}
	}

	framesSize, err := stdlibSize(g)
	if err != nil {
		return fmt.Errorf("encoding after frame optimization: %w", err)
	}
	framesDelta := baselineSize - framesSize

	printf("      Size (standard LZW):  %s, from %s unoptimized\n",
		fmtBytes(framesSize), fmtBytes(baselineSize))
	if framesDelta >= 0 {
		printf("      Saved by frame opt:   %s  (%s)\n",
			fmtBytes(framesDelta), fmtPct(framesDelta, baselineSize))
	} else {
		printf("      Delta from frame opt: +%s  (%s — the frames compress worse this way)\n",
			fmtBytes(-framesDelta), fmtPct(-framesDelta, baselineSize))
	}

	workers := resolvedConcurrency(cfg.concurrency)
	if workers == 1 {
		printf("\n[2/2] LZW optimization (sequential)\n")
	} else {
		printf("\n[2/2] LZW optimization (%d workers)\n", workers)
	}

	nFrames := len(g.Image)
	var lastProgress string
	encOpts := gifenc.Options{
		LZW:         &cfg.lzw,
		Concurrency: cfg.concurrency,
		Progress: func(p gifenc.Progress) {
			pct := 0.0
			if p.BytesTotal > 0 {
				pct = 100.0 * float64(p.BytesDone) / float64(p.BytesTotal)
			}
			s := fmt.Sprintf("\r      Encoding: %d/%d frames  %3.1f%%   ", p.FramesDone, nFrames, pct)
			if s != lastProgress {
				lastProgress = s
				printf("%s", s)
			}
		},
	}

	var outBuf bytes.Buffer
	if err := gifenc.EncodeAll(ctx, &outBuf, g, &encOpts); err != nil {
		return fmt.Errorf("LZW encoding: %w", err)
	}
	printf("\r                                        \r") // clear progress line
	finalSize := outBuf.Len()
	lzwDelta := framesSize - finalSize

	printf("      Final size:             %s\n", fmtBytes(finalSize))
	if lzwDelta >= 0 {
		printf("      Saved by LZW opt:      %s  (%s of intermediate)\n",
			fmtBytes(lzwDelta), fmtPct(lzwDelta, framesSize))
	} else {
		printf("      Delta from LZW opt:    +%s  (no LZW improvement achieved)\n",
			fmtBytes(-lzwDelta))
	}

	totalDelta := originalSize - finalSize
	printf("\n─────────────────────────────────────────\n")
	printf("  Original:    %s\n", fmtBytes(originalSize))
	printf("  Final:       %s\n", fmtBytes(finalSize))
	if totalDelta >= 0 {
		printf("  Total saved: %s  (%s)\n", fmtBytes(totalDelta), fmtPct(totalDelta, originalSize))
	} else {
		printf("  Total delta: +%s  (output is larger than input)\n", fmtBytes(-totalDelta))
	}
	printf("    frame opt: %s  (%s of the unoptimized baseline)\n",
		fmtSignedBytes(framesDelta), fmtPct(framesDelta, baselineSize))
	printf("    LZW opt:   %s  (%s of intermediate)\n", fmtSignedBytes(lzwDelta), fmtPct(lzwDelta, framesSize))
	printf("─────────────────────────────────────────\n")

	if cfg.verify {
		out, err := gifdecode.Decode(outBuf.Bytes(), 0)
		if err != nil {
			return fmt.Errorf("verifying: the result did not decode: %w", err)
		}
		res := gifdiff.Compare(reference, out)
		if tol := max(cfg.frames.LossyTransparencyTolerance, cfg.frames.LossyColorTolerance); tol > 0 {
			if beyond := res.Beyond(tol); beyond.HasVisualDiff() {
				return fmt.Errorf("verifying: the result differs by more than the tolerance of %d:\n  %s",
					tol, strings.Join(beyond.VisualMessages(), "\n  "))
			}
			printf("  Verified:    pixels off by up to %d of the %d allowed, structure and timing unchanged%s\n",
				res.MaxDelta(), tol, against)
		} else if res.HasVisualDiff() {
			return fmt.Errorf("verifying: the result renders differently:\n  %s",
				strings.Join(res.VisualMessages(), "\n  "))
		} else {
			printf("  Verified:    no visual differences%s\n", against)
		}
	}

	result := outBuf.Bytes()
	if len(result) >= originalSize && !resized(g, width, height) {
		result = inputData
		printf("  Kept the input file, because the result is not smaller\n")
	}

	if outPath == "-" {
		if _, err := stdout.Write(result); err != nil {
			return fmt.Errorf("writing to stdout: %w", err)
		}
	} else {
		if err := os.WriteFile(outPath, result, 0o644); err != nil { //nolint:gosec // the CLI writes where it is told to
			return fmt.Errorf("writing %s: %w", outPath, err)
		}
		printf("Output: %s\n\n", outPath)
	}
	return nil
}

// changedFlags returns the flags for what target.Search changed.
func changedFlags(before, after frames.Config) string {
	var s strings.Builder
	for _, f := range []struct {
		name          string
		before, after int
	}{
		{"lossy-max-colors", before.LossyMaxColors, after.LossyMaxColors},
		{"lossy-max-width", before.LossyMaxWidth, after.LossyMaxWidth},
		{"lossy-max-height", before.LossyMaxHeight, after.LossyMaxHeight},
	} {
		if f.before != f.after {
			fmt.Fprintf(&s, " -%s %d", f.name, f.after)
		}
	}
	if s.Len() == 0 {
		return " no change needed"
	}
	return s.String()
}

// resized reports whether g's screen is not width x height. The input can't take its place then.
func resized(g *gif.GIF, width, height int) bool {
	w, h := gifcanvas.Size(g)
	return w != width || h != height
}

// stdlibSize returns the size of g when written by image/gif, the baseline for
// measuring frame optimization.
func stdlibSize(g *gif.GIF) (int, error) {
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		return 0, err
	}
	return buf.Len(), nil
}

func fmtBytes(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB (%d B)", float64(n)/1024, n)
	default:
		return fmt.Sprintf("%.2f MB (%d B)", float64(n)/(1024*1024), n)
	}
}

func fmtSignedBytes(n int) string {
	if n < 0 {
		return "+" + fmtBytes(-n)
	}
	return "-" + fmtBytes(n)
}

func fmtPct(saved, total int) string {
	if total == 0 {
		return "0.0%"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(saved)/float64(total))
}
