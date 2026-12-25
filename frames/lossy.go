package frames

import (
	"image/color"
	"math/bits"
)

// lossyMatcher draws a frame in colors that are only close to the right ones, chosen so that
// the pixels repeat strings an LZW encoder has already seen.
//
// It runs a greedy LZW encoder that resets its dictionary where compress/lzw does. Each
// match may use, for every pixel, any color within a tolerance of the wanted one, or leave
// the pixel transparent if the canvas is. The longest match wins, and among those the one
// with the least error.
//
// A pixel's error is carried along its row, as in error diffusion. Without that, long matches
// smear gradients into streaks: every pixel is within the tolerance, but neighbors are all off
// in the same direction.
type lossyMatcher struct {
	// The dictionary is a tree. child is the first of the codes that extend a code by one
	// symbol, sibling the next one that extends the same code, and 0 is none.
	child, sibling, parent [lzwMaxCode + 1]uint16
	symbol                 [lzwMaxCode + 1]byte

	colors [maxColors]colorError
	// similar[i] are the entries that may be drawn for palette entry i, and isSimilar the
	// same as a table.
	similar   [maxColors][]byte
	isSimilar [maxColors][maxColors]bool

	// strings are the dictionary strings that match so far, and longer those that still do
	// one pixel later.
	strings, longer []lossyMatch
}

// lossyMatch is a dictionary string that may be drawn for the pixels at some position.
type lossyMatch struct {
	code  uint16
	first byte // the first symbol of the string
	// cost is the sum of the squared errors, and carry the error passed to the next pixel.
	cost  int32
	carry colorError
}

// colorError is the difference between two colors in each channel.
type colorError [3]int16

func (e colorError) minus(o colorError) colorError {
	return colorError{e[0] - o[0], e[1] - o[1], e[2] - o[2]}
}

func (e colorError) within(tol int16) bool {
	return max(e[0], -e[0]) <= tol && max(e[1], -e[1]) <= tol && max(e[2], -e[2]) <= tol
}

// setPalette fills in the tables of similar colors. Entries from limit up are not used.
func (m *lossyMatcher) setPalette(palette color.Palette, tol, limit int) {
	opaque := make([]bool, len(palette))
	for i, c := range palette {
		r, g, b, _ := c.RGBA()
		m.colors[i] = colorError{int16(r >> 8), int16(g >> 8), int16(b >> 8)}
		opaque[i] = !isColorTransparent(c)
	}
	for i := range palette {
		m.similar[i] = m.similar[i][:0]
		for j := range palette {
			ok := i == j || j < limit && opaque[i] && opaque[j] && m.colors[i].minus(m.colors[j]).within(int16(tol))
			m.isSimilar[i][j] = ok
			if ok {
				m.similar[i] = append(m.similar[i], byte(j))
			}
		}
	}
}

// draw sets out to the pixels of d drawn in colors within tol of d.painted. If skip is set,
// pixels with the flag matchTolerant may be left transparent instead.
func (m *lossyMatcher) draw(out []byte, d *delta, pal *paletteIndex, tol int, skip bool) {
	painted, dx := d.painted, d.diff.Dx()
	var or byte
	for _, v := range painted {
		or |= v
	}
	if pal.transparent >= 0 {
		or |= byte(pal.transparent)
	}
	clearCode := 1 << max(bits.Len8(or), 2) // as gifpix.LitWidth finds
	m.setPalette(pal.palette, tol, clearCode)
	clear(m.child[:clearCode])

	// drawAs returns the error of drawing pixel i with symbol s, and the error carried from
	// it, or false if that is not allowed.
	drawAs := func(i int, s byte, carry colorError) (cost int32, _ colorError, ok bool) {
		want := painted[i]
		var e colorError
		switch {
		case int(s) == pal.transparent && s != want:
			if !skip || d.matches[i]&matchTolerant == 0 {
				return 0, e, false
			}
			have := d.canvas.Pix[d.canvas.PixOffset(d.diff.Min.X+i%dx, d.diff.Min.Y+i/dx):][:3]
			e = m.colors[want].minus(colorError{int16(have[0]), int16(have[1]), int16(have[2])})
		case !m.isSimilar[want][s]:
			return 0, e, false
		default:
			e = m.colors[want].minus(m.colors[s])
		}
		r, g, b := int32(e[0]), int32(e[1]), int32(e[2])
		cost = r*r + g*g + b*b
		if i%dx != 0 {
			for c := range e {
				e[c] += carry[c] * 3 / 4
			}
			// The right color is always allowed, so that there is one.
			if cost > 0 && !e.within(int16(tol)) {
				return 0, e, false
			}
		}
		return cost, e, true
	}

	lastCode := clearCode + 1
	previous := -1 // the code of the previous match, or -1 after a reset
	var carry colorError
	for pos := 0; pos < len(painted); {
		// Every match adds an entry: the previous match followed by the first symbol of
		// this one. That makes it available to this match already, if it starts right.
		entry := uint16(lastCode + 1)
		m.child[entry] = 0

		m.strings = m.strings[:0]
		start := func(s byte) {
			if cost, e, ok := drawAs(pos, s, carry); ok {
				m.strings = append(m.strings, lossyMatch{code: uint16(s), first: s, cost: cost, carry: e})
			}
		}
		for _, s := range m.similar[painted[pos]] {
			start(s)
		}
		if t := pal.transparent; t >= 0 && int(painted[pos]) != t {
			start(byte(t))
		}

		length := 1
		for ; pos+length < len(painted); length++ {
			i := pos + length
			m.longer = m.longer[:0]
			for _, f := range m.strings {
				for c := m.child[f.code]; c != 0; c = m.sibling[c] {
					if cost, e, ok := drawAs(i, m.symbol[c], f.carry); ok {
						m.longer = append(m.longer, lossyMatch{code: c, first: f.first, cost: f.cost + cost, carry: e})
					}
				}
				if int(f.code) == previous {
					if cost, e, ok := drawAs(i, f.first, f.carry); ok {
						m.longer = append(m.longer, lossyMatch{code: entry, first: f.first, cost: f.cost + cost, carry: e})
					}
				}
			}
			if len(m.longer) == 0 {
				break
			}
			m.strings, m.longer = m.longer, m.strings
		}
		best := m.strings[0]
		for _, f := range m.strings[1:] {
			if f.cost < best.cost {
				best = f
			}
		}
		carry = best.carry

		if previous >= 0 {
			lastCode++
			m.parent[entry], m.symbol[entry] = uint16(previous), best.first
			m.sibling[entry], m.child[previous] = m.child[previous], entry
		}
		c := best.code
		for i := pos + length - 1; i > pos; i-- {
			out[i] = m.symbol[c]
			c = m.parent[c]
		}
		out[pos] = best.first
		pos += length
		previous = int(best.code)
		if lastCode == lzwMaxCode-1 {
			clear(m.child[:clearCode])
			lastCode, previous = clearCode+1, -1
		}
	}
}
