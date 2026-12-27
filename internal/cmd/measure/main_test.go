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

func TestRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "in.gif")
	var in bytes.Buffer
	if err := gif.EncodeAll(&in, giftest.ByName("full-frames-opaque")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, in.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-settings", "O0,O1,O2,p8,g8r,n8", "-lossy-color-tolerance", "9", "-lossy-max-colors", "3", "-lossy-dither", "-lossy-max-width", "13", "-lossy-max-height", "11", "-lossy-drop-frames", "2", path, path}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code %d: %s", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if want := 7; len(lines) != want { // a header, two files, three summaries and the frame time
		t.Errorf("%d lines, want %d:\n%s", len(lines), want, stdout.String())
	}
}

func TestRunRejects(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"-settings", "", "in.gif"},
		{"-settings", "O4", "in.gif"},
		{"-settings", "x1", "in.gif"},
		{"-settings", "O2r", "in.gif"},
		{"-settings", "r", "in.gif"},
		{"-settings", "p0", "in.gif"},
		{"-settings", "p-5", "in.gif"},
		{"-settings", "O2,", "in.gif"},
		{"missing.gif"},
		{"-unknown"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code == 0 {
			t.Errorf("%q was accepted", args)
		}
		if stderr.Len() == 0 {
			t.Errorf("%q: no error was reported", args)
		}
	}
}
