// Command measure reports how large the encoder's output is, and how long it takes, for a
// set of GIFs at several settings. It is for choosing defaults and catching regressions.
//
// Sizes are what the encoder writes, even when that is larger than the input. gifopt keeps
// the input in that case, which would hide a regression.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"image/gif"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"samuelks.com/gifopt"
	"samuelks.com/gifopt/frames"
	"samuelks.com/gifopt/gifdiff"
	"samuelks.com/gifopt/gifenc"
	"samuelks.com/gifopt/internal/gifdecode"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// setting is one way of encoding every file.
type setting struct {
	name string
	// optimizeFrames is false only for O0.
	optimizeFrames bool
	lzw            gifenc.LZWOptions
}

const settingSyntax = "want O and a level, or p, g or n, a number and optionally r"

// parseSetting reads a gifopt level, O0 to O3, or a number of block starts to search: p256
// with the default matching, g256 with greedy matching, or n256 with non-greedy matching
// only. An r at the end, as in p64r, refines the search.
func parseSetting(name string) (setting, error) {
	s := setting{name: name, optimizeFrames: true, lzw: gifenc.DefaultLZWOptions()}
	if name == "" {
		return s, errors.New("empty setting")
	}
	kind := name[0]
	digits, refine := strings.CutSuffix(name[1:], "r")
	n, err := strconv.Atoi(digits)
	if err != nil || kind == 'O' && refine {
		return s, fmt.Errorf("setting %q: %s", name, settingSyntax)
	}
	if kind == 'O' && n == 0 {
		s.optimizeFrames = false
		kind, n = 'g', 1
	}
	switch {
	case kind == 'O' && n > 0:
		opts, err := gifopt.Options{Level: gifopt.Level(n)}.EncoderOptions()
		if err != nil {
			return s, err
		}
		s.lzw = *opts.LZW
	case (kind == 'p' || kind == 'g' || kind == 'n') && n > 0:
		s.lzw.AlignmentPositions, s.lzw.Refine = n, refine
		switch kind {
		case 'g':
			s.lzw.NonGreedy, s.lzw.SmartGreedy = false, false
		case 'n':
			s.lzw.SmartGreedy = false
		}
	default:
		return s, fmt.Errorf("setting %q: %s", name, settingSyntax)
	}
	return s, nil
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("measure", flag.ContinueOnError)
	flags.SetOutput(stderr)
	names := flags.String("settings", "O1,O2",
		"comma-separated settings: O0 to O3 for a gifopt level, or a letter and a number of block starts "+
			"to search: p for the default matching, g for greedy, n for non-greedy only, "+
			"and an r at the end to refine the search")
	var cfg frames.Config
	flags.IntVar(&cfg.LossyMaxWidth, "lossy-max-width", 0, "see gifopt; not used by O0")
	flags.IntVar(&cfg.LossyMaxHeight, "lossy-max-height", 0, "see gifopt; not used by O0")
	flags.IntVar(&cfg.LossyMaxColors, "lossy-max-colors", 0, "see gifopt; not used by O0")
	flags.BoolVar(&cfg.LossyDither, "lossy-dither", false, "see gifopt; not used by O0")
	flags.IntVar(&cfg.LossyDropFrames, "lossy-drop-frames", 0, "see gifopt; not used by O0")
	flags.IntVar(&cfg.LossyColorTolerance, "lossy-color-tolerance", 0, "see gifopt; not used by O0")
	flags.IntVar(&cfg.LossyTransparencyTolerance, "lossy-transparency-tolerance", 0, "see gifopt; not used by O0")
	flags.IntVar(&cfg.Concurrency, "concurrency", 0, "number of parallel workers (0 = runtime.NumCPU())")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if err := measure(stdout, flags.Args(), strings.Split(*names, ","), cfg); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err) //nolint:errcheck // there is nowhere left to report to
		return 1
	}
	return 0
}

// measure writes a table with a row for each file and a column for each setting.
func measure(w io.Writer, paths, names []string, cfg frames.Config) error {
	if len(paths) == 0 {
		return errors.New("no input files")
	}
	settings := make([]setting, len(names))
	for i, name := range names {
		var err error
		if settings[i], err = parseSetting(name); err != nil {
			return err
		}
	}

	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	row := func(name string, input any, cells func(i int) string) {
		fmt.Fprintf(table, "%v\t", input) //nolint:errcheck // Flush reports the error
		for i := range settings {
			fmt.Fprintf(table, "%s\t", cells(i)) //nolint:errcheck // Flush reports the error
		}
		fmt.Fprintf(table, "  %s\n", name) //nolint:errcheck // Flush reports the error
	}
	row("file", "input", func(i int) string { return settings[i].name })

	totalInput := 0
	totals := make([]int, len(settings))
	times := make([]time.Duration, len(settings))
	var framesTime time.Duration
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		totalInput += len(data)

		original, err := gifdecode.Decode(data, 0)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		optimized, err := gifdecode.Decode(data, 0)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		start := time.Now()
		if err := frames.Optimize(context.Background(), optimized, cfg); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		framesTime += time.Since(start)
		// What the optimized frames have to look like.
		reference, err := gifdecode.Decode(data, 0)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if err := frames.Reference(context.Background(), reference, cfg); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}

		sizes := make([]int, len(settings))
		for i, s := range settings {
			g, want := original, original
			if s.optimizeFrames {
				g, want = optimized, reference
			}
			start := time.Now()
			sizes[i], err = encodedSize(g, want, s.lzw, cfg, func() { times[i] += time.Since(start) })
			if err != nil {
				return fmt.Errorf("%s at %s: %w", path, s.name, err)
			}
			totals[i] += sizes[i]
		}
		row(filepath.Base(path), len(data), func(i int) string { return strconv.Itoa(sizes[i]) })
	}

	row("total", totalInput, func(i int) string { return strconv.Itoa(totals[i]) })
	row("compared to the first setting", "", func(i int) string {
		return fmt.Sprintf("%+.2f%%", 100*float64(totals[i]-totals[0])/float64(totals[0]))
	})
	row("encoding time", "", func(i int) string { return fmt.Sprintf("%.2fs", times[i].Seconds()) })
	if err := table.Flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "frame optimization time: %.2fs\n", framesTime.Seconds())
	return err
}

// encodedSize encodes g, calls encoded, and checks that the result renders like want,
// within the tolerance in cfg.
func encodedSize(g, want *gif.GIF, lzw gifenc.LZWOptions, cfg frames.Config, encoded func()) (int, error) {
	var buf bytes.Buffer
	err := gifenc.EncodeAll(context.Background(), &buf, g, &gifenc.Options{LZW: &lzw, Concurrency: cfg.Concurrency})
	encoded()
	if err != nil {
		return 0, err
	}
	out, err := gifdecode.Decode(buf.Bytes(), 0)
	if err != nil {
		return 0, fmt.Errorf("the result did not decode: %w", err)
	}
	tol := max(cfg.LossyColorTolerance, cfg.LossyTransparencyTolerance)
	if res := gifdiff.Compare(want, out).Beyond(tol); res.HasVisualDiff() {
		return 0, fmt.Errorf("the result renders differently: %s", strings.Join(res.VisualMessages(), "; "))
	}
	return buf.Len(), nil
}
