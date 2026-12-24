// Command gifdiff compares two GIF files for visual differences.
//
// Each GIF is composited and consecutive identical frames coalesced, so an optimized
// GIF compares equal to its original as long as it renders the same animation.
//
// Visual differences exit 1. Structural differences that do not change what a viewer
// sees are reported as info only. Exit code 2 means a file could not be read.
package main

import (
	"errors"
	"flag"
	"fmt"
	"image/gif"
	"io"
	"os"

	"samuelks.com/gifopt/gifdiff"
	"samuelks.com/gifopt/internal/gifdecode"
)

// Exit codes.
const (
	exitSame      = 0
	exitDifferent = 1
	exitError     = 2
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes the command and returns its exit code.
func run(args []string, stdout, stderr io.Writer) int {
	printTo := func(w io.Writer, format string, args ...any) {
		fmt.Fprintf(w, format, args...) //nolint:errcheck // the exit code still carries the result
	}

	flags := flag.NewFlagSet("gifdiff", flag.ContinueOnError)
	flags.SetOutput(stderr)
	verbose := flags.Bool("v", false, "report animation statistics even when the GIFs match")
	flags.Usage = func() {
		printTo(stderr, "Usage: gifdiff [options] <a.gif> <b.gif>\n\n")
		printTo(stderr, "Compares two GIF files for visual differences.\n")
		printTo(stderr, "Frames are composited and coalesced first, so structural changes\n")
		printTo(stderr, "(merged frames, shrunk bounds, rewritten palettes) are not differences.\n\n")
		printTo(stderr, "Exit codes: 0 = identical, 1 = visual difference, 2 = error.\n\n")
		printTo(stderr, "Options:\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitSame
		}
		return exitError
	}
	if flags.NArg() != 2 {
		flags.Usage()
		return exitError
	}

	var gifs [2]*gif.GIF
	for i, path := range flags.Args() {
		g, err := loadGIF(path)
		if err != nil {
			printTo(stderr, "error: reading %s: %v\n", path, err)
			return exitError
		}
		gifs[i] = g
	}

	res := gifdiff.Compare(gifs[0], gifs[1])

	for _, m := range res.VisualMessages() {
		printTo(stdout, "visual: %s\n", m)
	}
	for _, m := range res.InfoMessages() {
		printTo(stdout, "info:   %s\n", m)
	}

	if res.HasVisualDiff() {
		return exitDifferent
	}

	if *verbose {
		printTo(stdout, "info:   %d frame(s) → %d state(s), %dcs, %dx%d\n",
			res.FramesA, res.StatesA, res.DurationA, res.SizeA.X, res.SizeA.Y)
		printTo(stdout, "info:   %d frame(s) → %d state(s), %dcs, %dx%d\n",
			res.FramesB, res.StatesB, res.DurationB, res.SizeB.X, res.SizeB.Y)
	}
	printTo(stdout, "ok: no visual differences found\n")
	return exitSame
}

func loadGIF(path string) (*gif.GIF, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return gifdecode.Decode(data, 0)
}
