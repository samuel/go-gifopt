gifopt
======

Makes GIFs smaller without changing what they look like.

API documentation: <https://pkg.go.dev/samuelks.com/gifopt>

```go
import "samuelks.com/gifopt"

err := gifopt.Optimize(ctx, output, input, nil) // io.Writer, io.Reader, *gifopt.Options
```

`Options` sets the optimization `Level` (fast, balanced or thorough, all lossless),
enables the lossy settings, and controls concurrency and progress reporting.
`OptimizeGIF` does the same for a `*gif.GIF` that is already decoded.

If the result would not be smaller than the input, `Optimize` and the `gifopt` command
write the input unchanged, unless you asked for another width or height. `OptimizeGIF` has no original file to fall back to, so it
always writes its result.

Canceling `ctx` stops the work and returns `ctx.Err()`. `Optimize` writes nothing in that
case. The other functions that take a context may have written part of the GIF, or partly
rewritten the frames. Reading the input and decoding it are not interrupted.

Give `Optimize` the file rather than decoding it yourself when you can. Go's `image/gif`
misreads a frame that has no graphic control extension: it reports the previous frame's
disposal method instead of none. `Optimize` and both commands correct this, but
`OptimizeGIF`, `frames.Optimize` and `gifdiff.Compare` can't tell that a decoded GIF was
misread, so they work from what `image/gif` reported.

For files from people you don't trust, set `Options.MaxPixels`. A few kilobytes of GIF can
take gigabytes to decode, and `Optimize` refuses such a file before decoding it. Limit the
size of the file itself separately, since `Optimize` reads all of it.

Optimization happens in two independent steps, and each can be used on its own:

- **Frame optimization** rewrites the frames so each one stores only what changed:
  smaller rectangles, transparency where the previous frame already has the right
  pixels, a shared color table or a small one of its own, and a disposal method per
  frame.
- **LZW optimization** compresses the pixel data better than a standard GIF encoder
  by searching for good places to restart the compression dictionary.

`gifopt.Optimize` runs exactly these two steps, each with its own defaults. To use a
setting that `Options` doesn't expose, call the steps directly. `Options.FramesConfig`
and `Options.EncoderOptions` return the settings a level uses, which you can start
from:

```go
import (
    "image/gif"

    "samuelks.com/gifopt/frames"
    "samuelks.com/gifopt/gifenc"
)

g, err := gif.DecodeAll(input)          // any *gif.GIF, decoded or built by hand
err = frames.Optimize(ctx, g, frames.Config{})
err = gifenc.EncodeAll(ctx, output, g, nil)  // like gif.EncodeAll; nil uses the defaults
```

Or from the command line:

```
go install samuelks.com/gifopt/cmd/gifopt@latest
go install samuelks.com/gifopt/cmd/gifdiff@latest

gifopt -verify animation.gif     # writes animation_opt.gif
gifopt -O 3 animation.gif        # 3 times slower, about 0.07% smaller
gifopt -lossy-color-tolerance 8 animation.gif  # smaller, with slightly wrong colors
gifopt -lossy-max-colors 64 animation.gif      # smaller, with fewer colors
gifopt -lossy-max-colors 32 -lossy-dither animation.gif  # even fewer, with a pattern instead of bands
gifopt -lossy-drop-frames 4 animation.gif      # smaller, without every fourth frame
gifopt -lossy-max-width 320 animation.gif      # scaled down to 320 pixels wide
gifopt -lossy-crop 10,20+300x200 animation.gif # only the 300x200 pixels from 10,20
gifopt -lossy-target-size 500K animation.gif   # as good as fits in 500 KB
gifdiff a.gif b.gif              # do these two render the same?
```

To offer the same settings in your own command, use `gifoptflag`:

```go
flags := gifoptflag.Register(flag.CommandLine) // samuelks.com/gifopt/gifoptflag
flag.Parse()
opts, err := flags.Options()
// ...
err = gifopt.OptimizeGIF(ctx, output, g, &opts)
```

The lossless guarantee
----------------------

Unless you turn on a setting with "Lossy" in its name, the output of `gifopt.Optimize`
always looks exactly like the input. Every other behavior of the library can change; this
one cannot.

The guarantee is checked, not assumed, in two places:

- **At run time.** Before the optimizer accepts a new frame, it draws the frame over
  the current canvas and compares the result to a rendering of the input. If a change
  can't be expressed exactly, because a color is missing from the frame's palette or
  no palette slot is free to mark a pixel transparent, the optimizer leaves the frames
  as they were instead of approximating them.
- **In the tests.** `frames/visual_test.go` optimizes every test fixture and every GIF
  in `frames/testdata/` under seventeen configurations. Each result is encoded, decoded, and
  compared to the input by what it renders. `frames/fuzz_test.go` does the same with
  thousands of random GIFs, and can search for more as a Go fuzz target. Both encoders
  are also tested on their own, so a failure points to either the optimizer or the
  encoder.

These settings can change what is shown. All are off by default, and all have "Lossy" in
their names:

- `frames.Config.LossyForceTransparentColor`: when a frame's palette is full, remaps
  its least-used color so a slot is free for transparency. A few pixels come out a
  nearby color.
- `frames.Config.LossyTransparencyTolerance`: lets a frame skip a pixel when the canvas
  is already within N steps per channel of the color the frame wants. A pixel can be
  off by up to N. The error does not build up over frames, because each frame is
  compared to what the output actually shows, not to the previous frame.
- `frames.Config.LossyColorTolerance`: also draws pixels in other palette colors, up to N
  steps per channel away, where that makes them repeat and compress better. It includes the
  previous setting at the same N. The error of each pixel is carried to the next one in
  the row, so gradients keep their average color instead of turning into streaks.
- `frames.Config.LossyMaxColors`: first reduces the whole animation to at most N colors,
  replacing each color with the closest one that is left. There is no limit on how far off
  a color can be.
- `frames.Config.LossyDither`: with the previous setting, mixes two of the colors in a fine
  pattern where none is close, which hides bands in smooth areas. The pattern stays in place
  from frame to frame, so still areas don't flicker.
- `frames.Config.LossyDropFrames`: drops one of every N frames and shows the one before it
  for longer, so the others still appear at the same time. Of every N, the one shown for the
  shortest time goes, which keeps frames the animation pauses on.
- `frames.Config.LossyCrop`: keeps only a part of the screen, which itself looks the same.
- `frames.Config.LossyMaxWidth` and `LossyMaxHeight`: scale the animation down until it fits,
  with the same proportions. Each pixel becomes the average of the area it covers, drawn in at
  most 255 colors for the whole animation.

`gifopt.Options.LossyTargetSize`, or `-lossy-target-size`, chooses some of these for you, to make
the result fit in a number of bytes. It reduces colors first, down to 32, then scales down to as
little as a tenth of the width and height. Any other lossy settings you give stay on. If the
result still can't fit, you get `ErrTargetSize` and no output; dropping frames may help then. A GIF
that fits without loss is not changed visibly. The command prints the settings it chose, and
`Options.FitTarget` returns them.

The tests check that no pixel is off by more than the two tolerances allow, and `gifopt
-verify` checks it for your file. With the settings after those two, both compare the result to
the input after those steps, which `frames.Reference` does on its own.

Speed and size
--------------

The defaults aim for a small file in a reasonable time. From the command line, `-O`
is the main setting. Each level is a measured trade-off between time and size, and no
level changes what the animation looks like:

| Level | Use | Size compared to `-O 3` | Time |
| --- | --- | --- | --- |
| `-O 1` | Fast. | +1.0% | 10x faster |
| `-O 2` | **Balanced, the default.** | +0.07% | 3x faster |
| `-O 3` | Thorough: the smallest output this encoder produces. | — | — |
| `-reencode-only` | Not a level. No frame optimization and the least search, as a baseline to compare to and not for real use. | +2.2% | 70x faster |

These figures are totals over an 18-file, 29.4 MB corpus, timed on 10 cores without
counting decoding. Per file, level 2 is at most 0.15% larger than level 3, and level 1 at
most 1.7%. Level 1's time is mostly frame optimization, not compression. A coarser search loses
more on larger frames, while the time it saves does not grow with frame size.

Any `-lzw-*` flag given explicitly overrides the level. In the library, `Options.Level`
accepts the levels as `LevelFast`, `LevelBalanced` and `LevelThorough`. The finer-grained
settings:

| Setting | Effect |
| --- | --- |
| `gifenc.LZWOptions.AlignmentPositions` | How many evenly spaced dictionary restart points the encoder searches per frame, besides the places where an encoder with a fixed reset would restart, which it always searches. Without `Refine`, encoding time is roughly proportional to it. With `Refine` it matters less: over the corpus, going from the default of 64 to 512, which is what `-O 3` does, makes the output 0.07% smaller and takes 4x as long. |
| `gifenc.LZWOptions.Refine` | Searches again around the restart points chosen, in ever smaller steps, down to single bytes. On by default. It makes the output 0.3% smaller and takes 1.7x as long, which is better than any number of evenly spaced positions does in that time. `-O 1` turns it off. |
| `gifenc.LZWOptions.Alignment` | The same setting, expressed as a fixed number of bytes. Prefer `AlignmentPositions`: 512 bytes gives 139 candidates in a 71 kB video frame but only one in a 4 kB cartoon frame, so a byte count can't set a consistent search effort across an animation. |
| `frames.Config.DisableFrameCompressibilityCheck` | The optimizer builds several transparency candidates per frame and compresses each one to find the smallest. Disabling this check saves about a third of the frame optimization time on one core, and almost nothing on ten, but makes output 2.4% larger overall and up to 31% larger on some files, so it is rarely worth it. |
| `gifenc.Options.Concurrency` | How many LZW searches run in parallel. Frames are compressed in parallel, and when fewer frames are left than workers, as at the end of an animation or in one with few frames, a frame's search spreads over the idle ones. Defaults to `runtime.NumCPU()`. The output is identical whatever the value, and frames are still written in order. |
| `frames.Config.Concurrency` | How many ways of drawing a frame are compared at once. Frames depend on each other, so they are still optimized one after another. On 10 cores this step takes less than half as long as on one, and four cores give most of that. Defaults to `runtime.NumCPU()`, and the output is identical whatever the value. `gifopt.Options.Concurrency` sets this and `gifenc.Options.Concurrency`. |
| `gifenc.LZWOptions.NonGreedy`, `SmartGreedy` | One-step lookahead matching, and trying greedy matching for each block as well. Both are on by default and should be set together. Together they save 0.3%, and at most about 1% on any file. Non-greedy matching on its own can compress *worse* than a plain greedy encoder; trying both prevents that. To go faster, turn both off: it is twice as fast as leaving them on. This is what `-O 1` does. |
| `frames.Config.LossyTransparencyTolerance` | Worth using on GIFs made from video. On flat, cartoon-like animations it has no effect, because their palettes are too coarse for a small tolerance to match anything. Over the corpus, a tolerance of 4 saves about 1% overall (up to 20% on one video-derived file, but one file comes out 3% larger) and 8 saves 16% overall (up to 48%). The change at 4 is invisible; at 8 it is hard to see but no longer negligible. |
| `frames.Config.LossyColorTolerance` | The setting for the smallest lossy output. Over the corpus, 4 saves 1.3%, 8 saves 18% and 16 saves 45% (up to 86%). Most of that comes from the transparency tolerance it includes: drawing in similar colors adds 1.5% at 8 and 3.8% at 16. It adds most where that tolerance finds little to do, 30% and 48% on one file with a new palette in every frame, and nothing where a palette has no two colors that close. A few files come out up to 3% larger than with the transparency tolerance alone. 8 is hard to notice; 16 loses fine texture in dark areas. Frame optimization takes about three times as long. |
| `frames.Config.LossyMaxColors` | Over the corpus, 128 saves 11%, 64 saves 27% and 32 saves 43%, and optimization takes no longer. It works on flat animations too, where the tolerances find little to do, but does nothing for a GIF that already has fewer colors. 128 is hard to notice on most files; 32 shows bands in smooth areas. With a `LossyColorTolerance` of 8, which saves 18% alone, 128 colors save 20% and 64 save 30%. The input can already come from a lossy encoder, which chose its pixels to compress well. New colors undo that, and one such file came out 18% larger than the input at 128, so `gifopt` kept the input. |
| `frames.Config.LossyDither` | For smooth areas at low `LossyMaxColors`, where bands stand out. The pattern shows up close. Over the corpus, files get 5% larger at 128 colors, 7% at 64, 9% at 32 and 14% at 16, and up to 27% on one flat animation at 32. Spending the same bytes on more colors instead gives about the same average error, so use it if bands bother you more than a fine texture. |
| `frames.Config.LossyDropFrames` | Over the corpus, 2 saves 43% and 4 saves 21%. That is less than the share of frames dropped, because the frames that are left differ more from each other. Motion gets less smooth: 2 halves the frame rate, which shows in anything but slow animations. It combines with the other settings. |
| `frames.Config.LossyMaxWidth`, `LossyMaxHeight` | The largest savings if the animation is shown small anyway. Over the corpus, whose files are 120 to 640 pixels wide, a width of 320 saves 36% and 240 saves 64%. Scaling a GIF down only a little can make it larger, because averaging blurs pixels that compressed well: one file from a lossy encoder grew 17% going from 370 to 320 pixels. With `LossyMaxColors` at 128 as well, it came out 5% smaller than the input. |
| `gifopt.Options.LossyTargetSize` | Results usually use 97% to 100% of the target, and at least 90% in tests on the corpus. It takes about 3 to 12 times as long, since it tries several settings. |

For reference, on a local corpus of 18 GIFs (29.4 MB in total, mostly files from the
web that were already optimized), the full pipeline writes 28.5 MB. Writing the same
optimized frames with `image/gif` produces 29.3 MB.

Packages
--------

| Package | What it does |
| --- | --- |
| `gifopt` | The entry point. `Optimize(ctx, w, r, opts)` runs the frame optimizer and the encoder in one call, at a chosen `Level`. |
| `frames` | The frame optimizer. `Optimize(ctx, g, cfg)` rewrites frames in place; `Scale(g, n)` enlarges every frame by an integer factor, `Downscale(ctx, g, w, h)` shrinks an animation to fit a size, `Crop(g, r)` cuts it to a rectangle, `ReduceColors(ctx, g, n)` reduces an animation to `n` colors, and `DropFrames(ctx, g, n)` drops one of every `n` frames. |
| `gifenc` | A GIF encoder with optimized LZW. `EncodeAll(ctx, w, g, opts)` and `Encode(ctx, w, m, opts)` mirror `image/gif`, plus a context; `Options` adds the LZW search settings, concurrency and progress reporting. |
| `gifdiff` | Compares two GIFs by what they render, not how they are structured, and merges consecutive frames that look identical. The optimizer's tests use it to check the output. |
| `gifoptflag` | Command-line flags for `gifopt.Options`, for other programs that write GIFs. `Register(fs)` adds `-O`, `-concurrency` and the `-lossy-*` flags to a `flag.FlagSet` |
| `cmd/gifopt` | Runs the optimizer and the encoder on one or more files and reports how much each step saved. `-verify` checks the result with gifdiff. |
| `cmd/gifdiff` | Reports visual differences between two GIFs. |

Rendering semantics
-------------------

The GIF specification leaves disposal behavior unclear in several places. This library
defines it in one package, `internal/gifcanvas`, and both the optimizer and the diff
tool render through it, so the tool that checks the optimizer always agrees with it on
what a GIF looks like:

- The canvas starts fully transparent, and `GIF.BackgroundIndex` is ignored. This
  matches what browsers do.
- A frame's transparent pixels leave the canvas unchanged. There is no alpha blending;
  each GIF pixel is either transparent or not.
- `DisposalBackground` clears the frame's rectangle to transparent.
- `DisposalPrevious` restores the canvas to how it was before the frame was drawn. The
  undefined value 4, which some encoders write for it, does the same, as in browsers.
- A delay of 0 or 1 is played as 10 hundredths of a second, as browsers do. Identical
  frames are merged only when the merged frame plays for the same time, so frames with
  these delays are kept.

Both input and output may use any of these disposal methods. The optimizer uses
`DisposalPrevious` where something moves over a background that then doesn't need to be
painted again, but never on the first frame, where decoders disagree on what it does. With
`frames.Config.DisableDisposalSelection` the output only uses `DisposalNone`, and
`DisposalBackground` where the animation needs it.

Attribution
-----------

The LZW encoder in `gifenc` uses techniques from [flexiGIF](https://create.stephan-brumme.com/flexigif-lossless-gif-lzw-optimization/)
by Stephan Brumme. flexiGIF combines two techniques, and its documentation credits both
to earlier work:

- **Flexible dictionary reset.** The GIF89a specification lets an encoder keep using a
  full dictionary instead of clearing it immediately. flexiGIF searches for the best
  places to clear it. Nayuki's [GIF optimizer](https://www.nayuki.io/page/gif-optimizer-java)
  described and implemented this approach earlier. This encoder starts with a coarse
  search, then repeats it in smaller steps around the places it chose. It also searches the places
  where an encoder with a fixed reset would clear it. A GIF from a lossy encoder has
  pixels chosen to match a dictionary reset at those places, and compresses much worse
  without them.
- **Non-greedy matching.** One-step lookahead, which sometimes takes a shorter match so
  the next one can be longer. It is standard in LZ77 compressors such as gzip.

The frame optimizer in `frames` incorporates some techniques from
[gifsicle](https://github.com/kohler/gifsicle) by Eddie Kohler, in particular the
difference bounds and the two transparency heuristics in its `src/opttemplate.c`.
Drawing in similar colors to lengthen LZW matches, and carrying the error along, follow its
`--lossy` option, by Kornel Lesiński.
