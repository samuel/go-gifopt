package main

import (
	"bytes"
	"errors"
	"image"
	"image/gif"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"samuelks.com/gifopt/gifenc"
	"samuelks.com/gifopt/internal/gifdecode"

	"samuelks.com/gifopt"
	"samuelks.com/gifopt/gifdiff"
	"samuelks.com/gifopt/internal/giftest"
)

func TestSettingsForLevel(t *testing.T) {
	t.Run("level 0 skips frame optimization", func(t *testing.T) {
		optimize, lzw, err := settingsForLevel(levelRepack)
		if err != nil {
			t.Fatal(err)
		}
		if optimize {
			t.Error("level 0 must not run frame optimization")
		}
		_, fast, err := settingsForLevel(int(gifopt.LevelFast))
		if err != nil {
			t.Fatal(err)
		}
		if lzw.AlignmentPositions >= fast.AlignmentPositions {
			t.Errorf("level 0 searches %d positions, not fewer than level 1's %d",
				lzw.AlignmentPositions, fast.AlignmentPositions)
		}
	})

	t.Run("levels 1 to 3 are the library's", func(t *testing.T) {
		for level := levelRepack + 1; level <= levelThorough; level++ {
			optimize, lzw, err := settingsForLevel(level)
			if err != nil {
				t.Fatalf("level %d: %v", level, err)
			}
			if !optimize {
				t.Errorf("level %d must run frame optimization", level)
			}
			want, err := gifopt.Options{Level: gifopt.Level(level)}.EncoderOptions()
			if err != nil {
				t.Fatal(err)
			}
			// DeepEqual rather than ==: LZWOptions carries a Progress func, which makes
			// it uncomparable. Both are nil here, which DeepEqual accepts.
			if !reflect.DeepEqual(lzw, *want.LZW) {
				t.Errorf("level %d differs from gifopt.Level(%d):\n got %+v\nwant %+v",
					level, level, lzw, *want.LZW)
			}
		}
	})

	t.Run("the default is the library default", func(t *testing.T) {
		// So that running with no flags matches gifopt.Optimize.
		if levelDefault != int(gifopt.LevelBalanced) {
			t.Errorf("default level %d, want %d", levelDefault, gifopt.LevelBalanced)
		}
	})

	t.Run("unknown levels are rejected", func(t *testing.T) {
		for _, level := range []int{-1, levelThorough + 1, 99} {
			if _, _, err := settingsForLevel(level); err == nil {
				t.Errorf("level %d was accepted", level)
			}
		}
	})
}

// allFlags sets every flag to a value that differs from its default at -O 1, with the
// change each makes to what level 1 gives.
var allFlags = []struct {
	name  string
	args  []string
	apply func(*options)
}{
	{"O", []string{"-O", "0"}, func(o *options) { o.optimizeFrames, o.lzw, _ = settingsForLevel(levelRepack) }},
	{"disable-compress-check", []string{"-disable-compress-check"}, func(o *options) { o.frames.DisableFrameCompressibilityCheck = true }},
	{"disable-transparency", []string{"-disable-transparency"}, func(o *options) { o.frames.DisableTransparencyBetweenFrames = true }},
	{"disable-disposal-selection", []string{"-disable-disposal-selection"}, func(o *options) { o.frames.DisableDisposalSelection = true }},
	{"lossy-force-transparent", []string{"-lossy-force-transparent"}, func(o *options) { o.frames.LossyForceTransparentColor = true }},
	{"lossy-crop", []string{"-lossy-crop", "10,20+30x40"}, func(o *options) { o.frames.LossyCrop = image.Rect(10, 20, 40, 60) }},
	{"lossy-max-width", []string{"-lossy-max-width", "320"}, func(o *options) { o.frames.LossyMaxWidth = 320 }},
	{"lossy-max-height", []string{"-lossy-max-height", "240"}, func(o *options) { o.frames.LossyMaxHeight = 240 }},
	{"lossy-target-size", []string{"-lossy-target-size", "1.5K"}, func(o *options) { o.targetSize = 1536 }},
	{"lossy-max-colors", []string{"-lossy-max-colors", "64"}, func(o *options) { o.frames.LossyMaxColors = 64 }},
	{"lossy-dither", []string{"-lossy-dither", "-lossy-max-colors", "64"}, func(o *options) { o.frames.LossyDither, o.frames.LossyMaxColors = true, 64 }},
	{"lossy-drop-frames", []string{"-lossy-drop-frames", "3"}, func(o *options) { o.frames.LossyDropFrames = 3 }},
	{"lossy-color-tolerance", []string{"-lossy-color-tolerance", "4"}, func(o *options) { o.frames.LossyColorTolerance = 4 }},
	{"lossy-transparency-tolerance", []string{"-lossy-transparency-tolerance", "4"}, func(o *options) { o.frames.LossyTransparencyTolerance = 4 }},
	{"max-pixels", []string{"-max-pixels", "99"}, func(o *options) { o.frames.MaxPixels = 99 }},
	{"lzw-alignment", []string{"-lzw-alignment", "77"}, func(o *options) { o.lzw.Alignment = 77 }},
	{"lzw-alignment-positions", []string{"-lzw-alignment-positions", "33"}, func(o *options) { o.lzw.AlignmentPositions = 33 }},
	{"lzw-refine", []string{"-lzw-refine"}, func(o *options) { o.lzw.Refine = true }},
	{"lzw-max-dict", []string{"-lzw-max-dict", "1000"}, func(o *options) { o.lzw.MaxDictionary = 1000 }},
	{"lzw-non-greedy", []string{"-lzw-non-greedy"}, func(o *options) { o.lzw.NonGreedy = true }},
	{"lzw-min-non-greedy-match", []string{"-lzw-min-non-greedy-match", "9"}, func(o *options) { o.lzw.MinNonGreedyMatch = 9 }},
	{"lzw-min-improvement", []string{"-lzw-min-improvement", "8"}, func(o *options) { o.lzw.MinImprovement = 8 }},
	{"lzw-split-runs", []string{"-lzw-split-runs"}, func(o *options) { o.lzw.SplitRuns = true }},
	{"lzw-smart-greedy", []string{"-lzw-smart-greedy"}, func(o *options) { o.lzw.SmartGreedy = true }},
	{"lzw-no-clear-code", []string{"-lzw-no-clear-code"}, func(o *options) { o.lzw.StartWithClearCode = false }},
	{"concurrency", []string{"-concurrency", "3"}, func(o *options) { o.concurrency, o.frames.Concurrency = 3, 3 }},
	{"verify", []string{"-verify"}, func(o *options) { o.verify = true }},
	{"o", []string{"-o", "out.gif"}, func(o *options) { o.output = "out.gif" }},
}

func TestFlagsOverrideLevel(t *testing.T) {
	parse := func(t *testing.T, args ...string) *options {
		t.Helper()
		var stderr bytes.Buffer
		opts, code := parseArgs(append(args, "in.gif"), &stderr)
		if opts == nil {
			t.Fatalf("exit code %d: %s", code, stderr.String())
		}
		return opts
	}

	covered := map[string]bool{}
	for _, tc := range allFlags {
		covered[tc.name] = true
		t.Run(tc.name, func(t *testing.T) {
			level1, want := parse(t, "-O", "1"), parse(t, "-O", "1")
			got := parse(t, append([]string{"-O", "1"}, tc.args...)...)
			tc.apply(want)
			if reflect.DeepEqual(want, level1) {
				t.Fatal("the test sets the flag to its default, which shows nothing")
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%v:\n got %+v\nwant %+v", tc.args, got, want)
			}
		})
	}

	var usage bytes.Buffer
	parseArgs([]string{"-h"}, &usage)
	for _, m := range regexp.MustCompile(`(?m)^  -(\S+)`).FindAllStringSubmatch(usage.String(), -1) {
		if !covered[m[1]] {
			t.Errorf("flag -%s is not in allFlags", m[1])
		}
	}
}

func TestDefaultOptions(t *testing.T) {
	opts, _ := parseArgs([]string{"in.gif"}, io.Discard)
	want := &options{
		inputs:   []string{"in.gif"},
		settings: settings{optimizeFrames: true, lzw: gifenc.DefaultLZWOptions()},
	}
	if !reflect.DeepEqual(opts, want) {
		t.Errorf("got %+v, want %+v", opts, want)
	}
}

// save writes g to a file and returns its path and contents.
func save(t *testing.T, g *gif.GIF) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "in.gif")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, buf.Bytes()
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// runCommand runs the command and checks its exit code.
func runCommand(t *testing.T, wantCode int, args ...string) (stdout, stderr string) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	if code := run(args, &outBuf, &errBuf); code != wantCode {
		t.Fatalf("gifopt %v: exit code %d, want %d\nstderr: %s", args, code, wantCode, errBuf.String())
	}
	return outBuf.String(), errBuf.String()
}

func TestRunMatchesLibrary(t *testing.T) {
	in, data := save(t, giftest.ByName("full-frames-opaque"))
	stdout, stderr := runCommand(t, 0, "-verify", in)

	var want bytes.Buffer
	if err := gifopt.Optimize(t.Context(), &want, bytes.NewReader(data), nil); err != nil {
		t.Fatal(err)
	}
	if want.Len() >= len(data) {
		t.Fatal("the fixture does not get smaller, so this shows nothing")
	}
	out := strings.TrimSuffix(in, ".gif") + "_opt.gif"
	if !bytes.Equal(read(t, out), want.Bytes()) {
		t.Error("the output differs from gifopt.Optimize")
	}
	if !bytes.Equal(read(t, in), data) {
		t.Error("the input was modified")
	}
	for _, s := range []string{"Final size", "no visual differences", "Output: " + out} {
		if !strings.Contains(stdout, s) {
			t.Errorf("the report lacks %q:\n%s", s, stdout)
		}
	}
	if stderr != "" {
		t.Errorf("unexpected stderr output: %q", stderr)
	}
}

func TestRunToStdout(t *testing.T) {
	in, data := save(t, giftest.ByName("full-frames-opaque"))
	stdout, stderr := runCommand(t, 0, "-verify", "-o", "-", in)

	want, err := gifdecode.Decode(data, 0)
	if err != nil {
		t.Fatal(err)
	}
	got, err := gifdecode.Decode([]byte(stdout), 0)
	if err != nil {
		t.Fatalf("stdout is not a GIF: %v", err)
	}
	if res := gifdiff.Compare(want, got); res.HasVisualDiff() {
		t.Errorf("the output renders differently:\n  %s", strings.Join(res.VisualMessages(), "\n  "))
	}
	if !strings.Contains(stderr, "Final size") {
		t.Error("the report did not go to stderr")
	}
}

func TestRunKeepsSmallerInput(t *testing.T) {
	var buf bytes.Buffer
	if err := gifopt.OptimizeGIF(t.Context(), &buf, giftest.Noise(), &gifopt.Options{Level: gifopt.LevelThorough}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.gif"), filepath.Join(dir, "out.gif")
	if err := os.WriteFile(in, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, _ := runCommand(t, 0, "-O", "0", "-o", out, in)
	if got := read(t, out); !bytes.Equal(got, buf.Bytes()) {
		t.Errorf("wrote %d bytes, want the %d-byte input unchanged", len(got), buf.Len())
	}
	if !strings.Contains(stdout, "Kept the input file") {
		t.Error("the report does not say the input was kept")
	}
}

// A file that fails must not stop the ones after it.
func TestRunResizesEvenIfLarger(t *testing.T) {
	in, data := save(t, giftest.Stripes())
	out := filepath.Join(t.TempDir(), "out.gif")
	runCommand(t, 0, "-verify", "-lossy-max-width", "190", "-o", out, in)
	got := read(t, out)
	if len(got) <= len(data) {
		t.Fatalf("the result has %d bytes and the input %d, so this tests nothing", len(got), len(data))
	}
	cfg, err := gif.DecodeConfig(bytes.NewReader(got))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Width != 190 || cfg.Height != 190 {
		t.Errorf("the result is %dx%d, want 190x190", cfg.Width, cfg.Height)
	}
}

func TestSizeFlag(t *testing.T) {
	for _, tc := range []struct {
		s    string
		want int
	}{{"1", 1}, {"500000", 500000}, {"2k", 2048}, {"500K", 512000}, {"1.5M", 1572864}, {"2m", 2097152}} {
		var f sizeFlag
		if err := f.Set(tc.s); err != nil || int(f) != tc.want {
			t.Errorf("%q is %d, %v, want %d", tc.s, f, err, tc.want)
		}
	}
	for _, s := range []string{"", "K", "0", "0.5", "-5", "5G", "5KB", "NaN", "Inf", "1e300", "9000M"} {
		var f sizeFlag
		if err := f.Set(s); err == nil {
			t.Errorf("%q was accepted as %d", s, f)
		}
	}
}

func TestRunTargetSize(t *testing.T) {
	in, data := save(t, giftest.Noise())
	out := filepath.Join(t.TempDir(), "out.gif")

	limit := len(data) / 3
	stdout, _ := runCommand(t, 0, "-verify", "-lossy-target-size", strconv.Itoa(limit), "-o", out, in)
	if n := len(read(t, out)); n > limit {
		t.Errorf("wrote %d bytes, want at most %d", n, limit)
	}
	if !regexp.MustCompile(`Settings for .*: -lossy-max-colors 32 -lossy-max-width \d+\n`).MatchString(stdout) {
		t.Errorf("the report lacks the settings:\n%s", stdout)
	}

	// One that fits already is optimized as usual.
	stdout, _ = runCommand(t, 0, "-lossy-target-size", strconv.Itoa(len(data)), "-o", out, in)
	if strings.Contains(stdout, "Settings for") {
		t.Errorf("a file that fits was searched:\n%s", stdout)
	}

	for _, args := range [][]string{{"-lossy-target-size", "20"}, {"-lossy-target-size", "500", "-O", "0"}} {
		out := filepath.Join(t.TempDir(), "out.gif")
		runCommand(t, 1, append(args, "-o", out, in)...)
		if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%v: an output file was written (stat error: %v)", args, err)
		}
	}
}

func TestCropFlag(t *testing.T) {
	for _, s := range []string{
		"", "10", "10,20", "10,20+30", "10,20+30x", "10,20+30x40x", "10,20+30x40 5", "10,20-30x40",
		"-1,0+5x5", "0,0+0x5", "0,0+5x-5", "0,0+70000x5", "99999999999999999999,0+5x5",
	} {
		var c cropFlag
		if err := c.Set(s); err == nil {
			t.Errorf("%q was accepted as %v", s, &c)
		}
	}
	var c cropFlag
	if err := c.Set("10,20+30x40"); err != nil || c.String() != "10,20+30x40" {
		t.Errorf("got %v, %v", &c, err)
	}
}

func TestRunContinuesAfterError(t *testing.T) {
	first, _ := save(t, giftest.ByName("full-frames-opaque"))
	last, _ := save(t, giftest.ByName("full-frames-opaque"))
	missing := filepath.Join(t.TempDir(), "missing.gif")
	_, stderr := runCommand(t, 1, first, missing, last)
	if !strings.Contains(stderr, missing) {
		t.Errorf("stderr does not name the file that failed: %q", stderr)
	}
	for _, in := range []string{first, last} {
		read(t, strings.TrimSuffix(in, ".gif")+"_opt.gif")
	}
}

// A failed check must not leave an output file behind.
func TestRunWritesNothingOnFailure(t *testing.T) {
	in, _ := save(t, giftest.ByName("full-256-palette"))
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"verify", []string{"-verify", "-lossy-force-transparent"}, "renders differently"},
		{"max pixels", []string{"-max-pixels", "10"}, "too many pixels"},
		{"crop", []string{"-lossy-crop", "5000,0+10x10"}, "cannot crop to"},
		{"max width", []string{"-lossy-max-width", "-1"}, "cannot scale to at most -1x0"},
		{"max colors", []string{"-lossy-max-colors", "1"}, "cannot reduce to 1 colors"},
		{"dither alone", []string{"-lossy-dither"}, "-lossy-dither needs -lossy-max-colors"},
		{"drop frames", []string{"-lossy-drop-frames", "1"}, "cannot drop one of every 1 frames"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out.gif")
			_, stderr := runCommand(t, 1, append(tc.args, "-o", out, in)...)
			if !strings.Contains(stderr, tc.want) {
				t.Errorf("stderr lacks %q: %q", tc.want, stderr)
			}
			if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("an output file was written (stat error: %v)", err)
			}
		})
	}
}

func TestRunVerifyLossy(t *testing.T) {
	in, _ := save(t, giftest.ByName("full-256-palette"))
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-lossy-transparency-tolerance", "8"}, "of the 8 allowed"},
		{[]string{"-lossy-color-tolerance", "9"}, "of the 9 allowed"},
		{[]string{"-lossy-color-tolerance", "4", "-lossy-transparency-tolerance", "7"}, "of the 7 allowed"},
		{[]string{"-lossy-max-colors", "16"}, "no visual differences, compared to the input reduced to 16 colors"},
		{[]string{"-lossy-max-colors", "16", "-lossy-dither"}, "reduced to 16 colors with dithering"},
		{[]string{"-lossy-max-colors", "64", "-lossy-color-tolerance", "9"}, "of the 9 allowed"},
		{[]string{"-lossy-drop-frames", "2"}, "no visual differences, compared to the input without one of every 2 frames"},
		{[]string{"-lossy-drop-frames", "2", "-lossy-max-colors", "16"}, "reduced to 16 colors and without one of every 2 frames"},
		{[]string{"-lossy-crop", "2,3+8x10"}, "compared to the input cropped to 2,3+8x10\n"},
		{[]string{"-lossy-crop", "2,3+12x6", "-lossy-max-width", "8", "-lossy-max-colors", "16"}, "cropped to 2,3+12x6 and scaled to 8x4 and reduced to 16 colors"},
		{[]string{"-lossy-max-height", "9"}, "Screen: 16x16 → 9x9"},
		{[]string{"-lossy-max-colors", "16", "-O", "0"}, "no visual differences\n"},
	} {
		stdout, _ := runCommand(t, 0, append(tc.args, "-verify", in)...)
		if !strings.Contains(stdout, tc.want) {
			t.Errorf("%v: the report lacks %q:\n%s", tc.args, tc.want, stdout)
		}
	}
}

func TestRunArguments(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		code int
		want string // in stderr
	}{
		{"help", []string{"-h"}, 0, "Usage: gifopt"},
		{"no files", nil, 1, "Usage: gifopt"},
		{"one output for two files", []string{"-o", "x.gif", "a.gif", "b.gif"}, 1, "multiple input files"},
		{"unknown level", []string{"-O", "9", "a.gif"}, 1, "unknown optimization level 9"},
		{"unknown flag", []string{"-nope", "a.gif"}, 2, "-nope"},
		{"bad value", []string{"-O", "fast", "a.gif"}, 2, "invalid value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr := runCommand(t, tc.code, tc.args...)
			if !strings.Contains(stderr, tc.want) {
				t.Errorf("stderr lacks %q: %q", tc.want, stderr)
			}
			if stdout != "" {
				t.Errorf("unexpected stdout output: %q", stdout)
			}
		})
	}
}
