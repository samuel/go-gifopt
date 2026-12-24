package main

import (
	"bytes"
	"image/gif"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"samuelks.com/gifopt/internal/giftest"
)

// save writes g to a file and returns its path.
func save(t *testing.T, g *gif.GIF) string {
	t.Helper()
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		t.Fatal(err)
	}
	return saveBytes(t, buf.Bytes())
}

func saveBytes(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "x.gif")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRun(t *testing.T) {
	const name = "no-graphic-control"
	base := save(t, giftest.ByName(name))

	looped := giftest.ByName(name)
	looped.LoopCount = 3

	slower := giftest.ByName(name)
	slower.Delay[0]++

	// What image/gif reports for base, where the third frame has no graphic control
	// extension to say otherwise.
	misread := giftest.ByName(name)
	misread.Disposal[2] = misread.Disposal[1]

	missing := filepath.Join(t.TempDir(), "missing.gif")
	invalid := saveBytes(t, []byte("not a GIF"))

	for _, tc := range []struct {
		name           string
		args           []string
		code           int
		stdout, stderr string // text each must contain; if empty, it must be empty
	}{
		{"same", []string{base, base}, 0, "ok: no visual differences", ""},
		{"verbose", []string{"-v", base, base}, 0, "4 frame(s) → 4 state(s)", ""},
		{"structure only", []string{base, save(t, looped)}, 0, "info: ", ""},
		{"timing", []string{base, save(t, slower)}, 1, "visual: ", ""},
		{"pixels", []string{base, save(t, misread)}, 1, "differing pixel(s)", ""},
		{"missing first file", []string{missing, base}, 2, "", missing},
		{"missing second file", []string{base, missing}, 2, "", missing},
		{"invalid file", []string{base, invalid}, 2, "", invalid},
		{"no files", nil, 2, "", "Usage: gifdiff"},
		{"one file", []string{base}, 2, "", "Usage: gifdiff"},
		{"three files", []string{base, base, base}, 2, "", "Usage: gifdiff"},
		{"unknown flag", []string{"-nope", base, base}, 2, "", "-nope"},
		{"help", []string{"-h"}, 0, "", "Usage: gifdiff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(tc.args, &stdout, &stderr); code != tc.code {
				t.Errorf("exit code %d, want %d", code, tc.code)
			}
			for _, s := range []struct{ name, got, want string }{
				{"stdout", stdout.String(), tc.stdout},
				{"stderr", stderr.String(), tc.stderr},
			} {
				if !strings.Contains(s.got, s.want) || (s.want == "" && s.got != "") {
					t.Errorf("%s is %q, want it to contain %q", s.name, s.got, s.want)
				}
			}
			if tc.code == 1 && strings.Contains(stdout.String(), "ok:") {
				t.Error("reported ok for GIFs that differ")
			}
		})
	}
}
