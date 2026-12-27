package gifoptflag

import (
	"bytes"
	"flag"
	"image"
	"io"
	"reflect"
	"strings"
	"testing"

	"samuelks.com/gifopt"
)

func parse(t *testing.T, args ...string) (gifopt.Options, error) {
	t.Helper()
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	f := Register(fs)
	if err := fs.Parse(args); err != nil {
		return gifopt.Options{}, err
	}
	return f.Options()
}

// TestOptions sets every flag, and checks that each field of gifopt.Options has one.
func TestOptions(t *testing.T) {
	got, err := parse(t,
		"-O", "3",
		"-concurrency", "4",
		"-lossy-crop", "10,20+30x40",
		"-lossy-max-width", "320",
		"-lossy-max-height", "240",
		"-lossy-max-colors", "64",
		"-lossy-dither",
		"-lossy-drop-frames", "3",
		"-lossy-color-tolerance", "5",
		"-lossy-transparency-tolerance", "6",
		"-lossy-force-transparent",
		"-lossy-target-size", "1.5K",
	)
	if err != nil {
		t.Fatal(err)
	}
	want := gifopt.Options{
		Level:                      gifopt.LevelThorough,
		Concurrency:                4,
		LossyCrop:                  image.Rect(10, 20, 40, 60),
		LossyMaxWidth:              320,
		LossyMaxHeight:             240,
		LossyMaxColors:             64,
		LossyDither:                true,
		LossyDropFrames:            3,
		LossyColorTolerance:        5,
		LossyTransparencyTolerance: 6,
		LossyForceTransparentColor: true,
		LossyTargetSize:            1536,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}

	noFlag := map[string]bool{"MaxPixels": true, "Progress": true}
	v := reflect.ValueOf(got)
	for i := range v.NumField() {
		if name := v.Type().Field(i).Name; v.Field(i).IsZero() != noFlag[name] {
			t.Errorf("Options.%s: no flag sets it %v, want %v", name, v.Field(i).IsZero(), noFlag[name])
		}
	}
}

func TestDefaults(t *testing.T) {
	got, err := parse(t)
	if err != nil {
		t.Fatal(err)
	}
	if want := (gifopt.Options{Level: gifopt.LevelBalanced}); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestLevel(t *testing.T) {
	for _, s := range []string{"", "0", "4", "-1", "fast"} {
		if _, err := parse(t, "-O", s); err == nil {
			t.Errorf("level %q was accepted", s)
		}
	}

	var usage bytes.Buffer
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(&usage)
	Register(fs)
	fs.PrintDefaults()
	if !strings.Contains(usage.String(), "(default 2)") {
		t.Errorf("the usage does not give the default level:\n%s", usage.String())
	}
}

func TestDither(t *testing.T) {
	if _, err := parse(t, "-lossy-dither"); err == nil {
		t.Error("-lossy-dither was accepted alone")
	}
	for _, args := range [][]string{{"-lossy-max-colors", "16"}, {"-lossy-target-size", "9K"}} {
		if _, err := parse(t, append(args, "-lossy-dither")...); err != nil {
			t.Errorf("%v: %v", args, err)
		}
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
