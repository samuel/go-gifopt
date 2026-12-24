package frames

import (
	"bytes"
	"image"
	"image/color"
)

// applyTransparencyRunBased sets out to pix, rows of dx palette indices, with the
// run-based transparency heuristic applied: matching pixels are only given the index tc
// when they form a group spanning two or more consecutive runs of different colors.
// Single-color runs are left opaque to avoid breaking surrounding LZW runs.
func applyTransparencyRunBased(out, pix []byte, matches []matchFlags, dx int, tc byte, match matchFlags) {
	copy(out, pix)
	for start := 0; start < len(pix); start += dx {
		row, outRow, matchRow := pix[start:][:dx], out[start:][:dx], matches[start:][:dx]
		// begin is the start of the current group of matching pixels, or -1 outside one.
		// committed is whether it spans two runs and so is being made transparent.
		begin, committed := -1, false
		for x, cur := range row {
			switch {
			case matchRow[x]&match == 0:
				begin, committed = -1, false
			case committed:
				outRow[x] = tc
			case begin < 0:
				begin = x
			case cur != row[x-1]:
				for i := begin; i <= x; i++ {
					outRow[i] = tc
				}
				committed = true
			}
		}
	}
}

// applyTransparencyMaximal sets out to pix with every matching pixel given the index tc,
// including the single-color runs applyTransparencyRunBased leaves opaque.
//
// This is gifsicle's t2_data variant. Which of the two wins depends on the image, so
// both are built and the smaller one kept.
func applyTransparencyMaximal(out, pix []byte, matches []matchFlags, tc byte, match matchFlags) {
	for i, cur := range pix {
		if matches[i]&match != 0 {
			cur = tc
		}
		out[i] = cur
	}
}

// isColorTransparent reports whether the color's alpha is zero.
func isColorTransparent(c color.Color) bool {
	_, _, _, a := c.RGBA()
	return a == 0
}

// colorEqual reports whether the colors are exactly equal.
func colorEqual(c1, c2 color.Color) bool {
	if c1 == c2 {
		return true
	}
	r1, g1, b1, a1 := c1.RGBA()
	r2, g2, b2, a2 := c2.RGBA()
	return [4]uint32{r1, g1, b1, a1} == [4]uint32{r2, g2, b2, a2}
}

// findTransparentColor returns the index of the first transparent entry, or -1.
func findTransparentColor(pal []color.Color) int {
	for i, c := range pal {
		_, _, _, a := c.RGBA()
		if a == 0 {
			return i
		}
	}
	return -1
}

// minOpaqueRect returns the smallest rectangle containing every opaque pixel.
func minOpaqueRect(im *image.Paletted) image.Rectangle {
	minY := 0
minYLoop:
	for ; minY < im.Rect.Dy(); minY++ {
		for x := range im.Bounds().Dx() {
			if !isColorTransparent(im.Palette[im.Pix[minY*im.Stride+x]]) {
				break minYLoop
			}
		}
	}
	if minY == im.Rect.Dy() {
		// No opaque pixels.
		return image.Rect(0, 0, 0, 0)
	}
	maxY := im.Rect.Dy()
maxYLoop:
	for ; maxY > minY; maxY-- {
		for x := range im.Bounds().Dx() {
			if !isColorTransparent(im.Palette[im.Pix[(maxY-1)*im.Stride+x]]) {
				break maxYLoop
			}
		}
	}
	minX := 0
minXLoop:
	for ; minX < im.Rect.Dx(); minX++ {
		for y := minY; y < maxY; y++ {
			if !isColorTransparent(im.Palette[im.Pix[y*im.Stride+minX]]) {
				break minXLoop
			}
		}
	}
	maxX := im.Rect.Dx()
maxXLoop:
	for ; maxX > minX; maxX-- {
		for y := minY; y < maxY; y++ {
			if !isColorTransparent(im.Palette[im.Pix[y*im.Stride+(maxX-1)]]) {
				break maxXLoop
			}
		}
	}
	return image.Rect(minX+im.Rect.Min.X, minY+im.Rect.Min.Y, maxX+im.Rect.Min.X, maxY+im.Rect.Min.Y)
}

// dedupeImagePalette replaces duplicate palette entries with removedColor and points
// their pixels at the first occurrence. Every transparent pixel is pointed at the first
// transparent entry of the result, because a GIF frame can declare only one.
//
// The palette is replaced rather than modified in place: gif.DecodeAll gives every
// frame the same global color table slice, so editing it would change other frames.
func dedupeImagePalette(im *image.Paletted, removedColor color.Color) {
	var remap [256]byte
	for i := range remap {
		remap[i] = byte(i)
	}
	var duplicates bool
	for i, c1 := range im.Palette[:len(im.Palette)-1] {
		if remap[i] != byte(i) {
			continue
		}
		for j, c2 := range im.Palette[i+1:] {
			if c1 == c2 {
				remap[byte(j+i+1)] = byte(i)
				duplicates = true
			}
		}
	}

	pal := append(color.Palette(nil), im.Palette...)
	for i := range pal {
		if remap[i] != byte(i) {
			pal[i] = removedColor
		}
	}
	if tc := findTransparentColor(pal); tc >= 0 {
		for i, c := range im.Palette {
			if i != tc && isColorTransparent(c) {
				remap[i] = byte(tc)
				duplicates = true
			}
		}
	}
	if !duplicates {
		return
	}

	im.Palette = pal
	for k, v := range im.Pix {
		im.Pix[k] = remap[v]
	}
}

// paletteEqual reports whether the two palettes are exactly the same. Entries must be
// the same color type, so RGBA does not match NRGBA.
func paletteEqual(p1, p2 []color.Color) bool {
	if len(p1) != len(p2) {
		return false
	}
	for i, c := range p1 {
		if c != p2[i] {
			return false
		}
	}
	return true
}

// palettedImageEqual reports whether the two paletted images have equal bounds and
// pixel colors. The palettes may differ.
//
// Rows are compared individually because a sub-image's stride can be wider than its
// bounds.
func palettedImageEqual(im1, im2 *image.Paletted) bool {
	if im1.Rect != im2.Rect {
		return false
	}
	samePalette := paletteEqual(im1.Palette, im2.Palette)
	dx := im1.Rect.Dx()
	for y := im1.Rect.Min.Y; y < im1.Rect.Max.Y; y++ {
		row1 := im1.Pix[im1.PixOffset(im1.Rect.Min.X, y):][:dx]
		row2 := im2.Pix[im2.PixOffset(im2.Rect.Min.X, y):][:dx]
		if samePalette {
			// Equal palettes mean equal indices are equal colors.
			if !bytes.Equal(row1, row2) {
				return false
			}
			continue
		}
		for x, v1 := range row1 {
			v2 := row2[x]
			if int(v1) >= len(im1.Palette) || int(v2) >= len(im2.Palette) {
				// Out-of-range index: report a difference rather than panic.
				return false
			}
			if !colorEqual(im1.Palette[v1], im2.Palette[v2]) {
				return false
			}
		}
	}
	return true
}

// clonePalettedImage returns a copy of im with the same bounds.
func clonePalettedImage(im *image.Paletted) *image.Paletted {
	out := image.NewPaletted(im.Rect, im.Palette)
	if out.Stride == im.Stride {
		copy(out.Pix, im.Pix)
	} else {
		for y := range im.Rect.Dy() {
			copy(out.Pix[y*out.Stride:y*out.Stride+out.Rect.Dx()], im.Pix[y*im.Stride:])
		}
	}
	return out
}

// paddedPaletteLen returns how many entries a palette of n colors occupies in a GIF
// color table: the next power of two, and never fewer than 2.
func paddedPaletteLen(n int) int {
	size := 2
	for size < n {
		size <<= 1
	}
	return size
}

// matchImagePalettes tries to build one global palette for every image. Colors are
// numbered in first-use order; numbering them by how many frames use each one was
// measured and came out no better.
//
// TODO: an optional threshold to merge similar colors, though requantizing the
// palette is probably the better way to go further.
func matchImagePalettes(ims []*image.Paletted, unusedColor color.Color) {
	colorMap := make(map[color.Color]int)
	var colors []color.Color
	// remap[i][j] is the global palette index for frame i's palette entry j.
	remap := make([][256]int, len(ims))
	for i, im := range ims {
		var counts [256]int
		dx := im.Rect.Dx()
		for y := im.Rect.Min.Y; y < im.Rect.Max.Y; y++ {
			off := im.PixOffset(im.Rect.Min.X, y)
			for _, b := range im.Pix[off : off+dx] {
				counts[b]++
			}
		}
		for j, c := range im.Palette {
			if j >= 256 || counts[j] == 0 {
				continue
			}
			if isColorTransparent(c) {
				// One entry for all of them, whatever their color type.
				c = unusedColor
			}
			k, ok := colorMap[c]
			if !ok {
				k = len(colors)
				colorMap[c] = k
				colors = append(colors, c)
			}
			remap[i][j] = k
		}
	}
	if len(colors) > 256 {
		// Unifying would mean dropping colors, so the frames keep their own palettes.
		return
	}

	// Pad to the next power of two, not to 256: a GIF color table is written at the
	// padded size, so 12 colors take 16 entries (48 bytes) rather than 256 (768).
	// Padding entries can also hold the transparent index.
	for n := paddedPaletteLen(len(colors)); len(colors) < n; {
		colors = append(colors, unusedColor)
	}

	// Every frame shares one slice to save memory. Encoders compare palette bytes,
	// not slices, to decide whether a frame needs a local color table. Callers that
	// modify one frame's palette must replace the slice, not write into it.
	for i, im := range ims {
		im.Palette = colors
		dx := im.Rect.Dx()
		for y := im.Rect.Min.Y; y < im.Rect.Max.Y; y++ {
			off := im.PixOffset(im.Rect.Min.X, y)
			row := im.Pix[off : off+dx]
			for j, b := range row {
				row[j] = byte(remap[i][b])
			}
		}
	}
}
