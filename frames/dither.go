package frames

import (
	"context"
	"image"
	"image/color"
	"image/gif"
)

const (
	// ditherSize is the width and height of the pattern that DitherColors repeats over the
	// screen, and ditherLevels how many pixels it has.
	ditherSize   = 4
	ditherLevels = ditherSize * ditherSize
	// ditherContrast is how much the difference between two mixed colors counts against
	// mixing them, compared to how far the mixture is from the wanted color. At 1, mixing
	// would never pay off, and at 0.5 gradients still show bands. Less than this makes the
	// pattern more visible and files larger.
	ditherContrast = 0.25
)

// ditherOrder is the order in which the pixels of the pattern change from one color to the
// other, as in a Bayer matrix. It spreads the pixels of each color as evenly as possible.
var ditherOrder = [ditherSize][ditherSize]uint8{
	{0, 8, 2, 10},
	{12, 4, 14, 6},
	{3, 11, 1, 9},
	{15, 7, 13, 5},
}

// DitherColors is ReduceColors with dithering: where no color it chose is close, it mixes two of
// them in a fine pattern. That hides the bands that few colors leave in smooth areas, but the
// pattern shows up close, and it compresses less well.
//
// The pattern depends only on the color and the place on the screen, so what doesn't change
// from one frame to the next still doesn't. Unlike ReduceColors, it replaces the pixels of every
// frame, and gives them all the same palette. It does nothing if g already has few enough
// colors.
//
// Optimize does this instead of ReduceColors when Config.LossyDither is set too.
//
// If ctx is done first, it returns ctx.Err() and leaves g alone, as with any error.
func DitherColors(ctx context.Context, g *gif.GIF, n int) error {
	chosen, err := chooseShownColors(ctx, g, n)
	if err != nil || chosen == nil {
		return err
	}

	pal := make(color.Palette, 0, len(chosen)+1)
	for _, c := range chosen {
		pal = append(pal, opaque(c))
	}
	transparent := uint8(len(pal))
	if reservesTransparency(g) {
		pal = append(pal, color.RGBA{})
	}

	mixtures := make(map[color.RGBA]mixture)
	for i, im := range g.Image {
		var mixes [maxColors]mixture
		for k, c := range im.Palette {
			if c == nil || isColorTransparent(c) {
				mixes[k] = mixture{low: transparent, high: transparent}
				continue
			}
			key := color.RGBAModel.Convert(c).(color.RGBA) //nolint:forcetypeassert // RGBAModel always returns RGBA.
			m, ok := mixtures[key]
			if !ok {
				m = mixColors(chosen, [3]int32{int32(key.R), int32(key.G), int32(key.B)})
				mixtures[key] = m
			}
			mixes[k] = m
		}
		g.Image[i] = dither(im, &mixes, pal)
	}
	if old, ok := g.Config.ColorModel.(color.Palette); ok {
		background := 0
		if k := int(g.BackgroundIndex); k < len(old) && old[k] != nil && !isColorTransparent(old[k]) {
			c := color.RGBAModel.Convert(old[k]).(color.RGBA) //nolint:forcetypeassert // RGBAModel always returns RGBA.
			background = nearestColor(chosen, [3]int32{int32(c.R), int32(c.G), int32(c.B)})
		}
		g.Config.ColorModel = pal
		g.BackgroundIndex = byte(background)
	}
	return nil
}

// dither returns im drawn with pal. mixes has the mixture for each color of im.
func dither(im *image.Paletted, mixes *[maxColors]mixture, pal color.Palette) *image.Paletted {
	out := image.NewPaletted(im.Rect, pal)
	width := im.Rect.Dx()
	for y := range im.Rect.Dy() {
		from, to := im.Pix[y*im.Stride:][:width], out.Pix[y*out.Stride:][:width]
		order := &ditherOrder[(im.Rect.Min.Y+y)&(ditherSize-1)]
		for x, k := range from {
			m := &mixes[k]
			if order[(im.Rect.Min.X+x)&(ditherSize-1)] < m.share {
				to[x] = m.high
			} else {
				to[x] = m.low
			}
		}
	}
	return out
}

// mixture is two colors, by index, of which high covers share out of ditherLevels pixels.
type mixture struct {
	low, high uint8
	share     uint8
}

// mixColors returns the mixture of the chosen colors that shows c best. Often that is just the
// closest one.
func mixColors(chosen [][3]int32, c [3]int32) mixture {
	near := nearestColor(chosen, c)
	base := chosen[near]
	var want [3]float64 // relative to base
	best := 0.0
	for i := range want {
		want[i] = float64(c[i] - base[i])
		best += want[i] * want[i]
	}

	other, share := near, 0
	for k, o := range chosen {
		var step [3]float64
		length, along := 0.0, 0.0
		for i := range step {
			step[i] = float64(o[i] - base[i])
			length += step[i] * step[i]
			along += step[i] * want[i]
		}
		if along <= 0 {
			continue
		}
		// As base is the closest, this is at most half.
		s := int(along/length*ditherLevels + 0.5)
		part := float64(s) / ditherLevels
		err := ditherContrast * part * (1 - part) * length
		for i := range step {
			d := want[i] - part*step[i]
			err += d * d
		}
		if err < best {
			best, other, share = err, k, s
		}
	}

	// The brighter color always takes the same pixels first, so that the pattern continues
	// where the closest color changes.
	if brightness(chosen[near]) > brightness(chosen[other]) {
		return mixture{low: uint8(other), high: uint8(near), share: uint8(ditherLevels - share)}
	}
	return mixture{low: uint8(near), high: uint8(other), share: uint8(share)}
}

// brightness returns how bright c looks, on no particular scale.
func brightness(c [3]int32) int32 {
	return 299*c[0] + 587*c[1] + 114*c[2]
}
