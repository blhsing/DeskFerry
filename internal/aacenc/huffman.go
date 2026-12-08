package aacenc

// Spectral noiseless coding (ISO/IEC 14496-3 4.6.3): Huffman codebooks
// 1-11 over quantized coefficients, section data and scalefactor deltas.

const (
	zeroHCB  = 0  // all-zero band, nothing transmitted
	escHCB   = 11 // escape codebook
	escLimit = 16 // codebook 11 sends |q| >= 16 as 16 plus an escape sequence
	maxQuant = 8191
	sfDelta  = 60 // largest scalefactor step the scalefactor codebook carries
	maxBooks = 12
)

// minBook is the smallest codebook able to carry magnitudes up to maxAbs.
func minBook(maxAbs int) int {
	switch {
	case maxAbs == 0:
		return zeroHCB
	case maxAbs == 1:
		return 1
	case maxAbs == 2:
		return 3
	case maxAbs <= 4:
		return 5
	case maxAbs <= 7:
		return 7
	case maxAbs <= 12:
		return 9
	}
	return escHCB
}

// codewordIndex returns the codebook symbol of the dim values at q and the
// number of sign and escape bits that follow the codeword.
func codewordIndex(book int, q []int32) (idx int, extra int) {
	cb := &spectrumCodebooks[book-1]
	if cb.Dim == 4 {
		a, b, c, d := int(q[0]), int(q[1]), int(q[2]), int(q[3])
		if cb.Signed {
			return 27*(a+1) + 9*(b+1) + 3*(c+1) + (d + 1), 0
		}
		a, b, c, d = iabs(a), iabs(b), iabs(c), iabs(d)
		return 27*a + 9*b + 3*c + d, nz(a) + nz(b) + nz(c) + nz(d)
	}
	a, b := int(q[0]), int(q[1])
	if cb.Signed {
		return 9*(a+4) + (b + 4), 0
	}
	a, b = iabs(a), iabs(b)
	extra = nz(a) + nz(b)
	if book == escHCB {
		if a >= escLimit {
			extra += escapeBits(a)
			a = escLimit
		}
		if b >= escLimit {
			extra += escapeBits(b)
			b = escLimit
		}
	}
	return (cb.LAV+1)*a + b, extra
}

// escapeBits is the length of the escape sequence for |q| >= 16:
// N ones, a zero, then an (N+4)-bit word, where 2^(N+4) <= |q| < 2^(N+5).
func escapeBits(v int) int {
	n := 0
	for v >= 1<<(n+5) {
		n++
	}
	return 2*n + 5
}

// bandBits counts the bits codebook book needs for q.
func bandBits(book int, q []int32) int {
	if book == zeroHCB {
		return 0
	}
	cb := &spectrumCodebooks[book-1]
	bits := 0
	for i := 0; i < len(q); i += cb.Dim {
		idx, extra := codewordIndex(book, q[i:])
		bits += int(cb.Bits[idx]) + extra
	}
	return bits
}

// writeBand writes q with codebook book.
func writeBand(w *bitWriter, book int, q []int32) {
	if book == zeroHCB {
		return
	}
	cb := &spectrumCodebooks[book-1]
	for i := 0; i < len(q); i += cb.Dim {
		vals := q[i : i+cb.Dim]
		idx, _ := codewordIndex(book, vals)
		w.write(uint32(cb.Codes[idx]), uint(cb.Bits[idx]))
		if cb.Signed {
			continue
		}
		for _, v := range vals {
			if v != 0 {
				w.write(uint32(v>>31&1), 1) // 1 = negative
			}
		}
		if book == escHCB {
			for _, v := range vals {
				if a := iabs(int(v)); a >= escLimit {
					n := uint(0)
					for a >= 1<<(n+5) {
						n++
					}
					w.write(1<<n-1, n) // n ones
					w.write(0, 1)
					w.write(uint32(a-1<<(n+4)), n+4)
				}
			}
		}
	}
}

// bookCosts fills cost[book] with the bits each usable codebook needs for q
// (a large value for unusable ones). Only the smallest usable pair of books
// and the next pair are tried: larger books are practically never cheaper.
func bookCosts(q []int32, maxAbs int, cost *[maxBooks]int) {
	for i := range cost {
		cost[i] = unusable
	}
	first := minBook(maxAbs)
	if first == zeroHCB {
		cost[zeroHCB] = 0
		first = 1
	}
	for b := first; b < first+4 && b <= escHCB; b++ {
		cost[b] = bandBits(b, q)
	}
	if cost[escHCB] == unusable && first+4 <= escHCB {
		// Keep the escape book reachable so sections can always merge.
		cost[escHCB] = bandBits(escHCB, q)
	}
}

const unusable = 1 << 28

// section is a run of bands coded with one codebook.
type section struct {
	book       int
	start, end int // band indices within the group
}

// sectionize chooses codebooks and section boundaries for one window group
// minimizing total bits: a dynamic program over bands where a section costs
// 4 bits of codebook number plus its length field.
// costs[b][book] are the band costs; lenBits/escVal are 5/31 (long) or 3/7
// (short). It returns the sections and their total bits including side info.
func sectionize(costs [][maxBooks]int, lenBits, escVal int, out []section) ([]section, int) {
	n := len(costs)
	out = out[:0]
	if n == 0 {
		return out, 0
	}
	// best[b][k]: cheapest coding of bands [0, b] whose last section uses k.
	// The section length field grows by lenBits every escVal bands; that is
	// charged when the run reaches the boundary, using a per-state run count.
	var best [64][maxBooks]int
	var run [64][maxBooks]int
	var from [64][maxBooks]int8 // previous band's book, or -1 when a new section starts here
	header := 4 + lenBits
	prevMin, prevArg := 0, 0
	for b := 0; b < n; b++ {
		curMin, curArg := unusable*4, 0
		for k := 0; k < maxBooks; k++ {
			c := costs[b][k]
			if c >= unusable {
				best[b][k] = unusable * 4
				continue
			}
			// New section starting at b.
			newCost := prevMin + header + c
			bestCost, src, r := newCost, int8(-1), 1
			if b > 0 && best[b-1][k] < unusable*4 {
				ext := best[b-1][k] + c
				if run[b-1][k]%escVal == escVal-1 {
					ext += lenBits
				}
				if ext <= bestCost {
					bestCost, src, r = ext, int8(k), run[b-1][k]+1
				}
			}
			best[b][k], from[b][k], run[b][k] = bestCost, src, r
			if bestCost < curMin {
				curMin, curArg = bestCost, k
			}
		}
		prevMin, prevArg = curMin, curArg
	}
	// Trace back from the cheapest final book.
	k := prevArg
	total := prevMin
	end := n
	b := n - 1
	var rev [64]section
	nrev := 0
	for b >= 0 {
		start := b
		for from[start][k] >= 0 {
			start--
		}
		rev[nrev] = section{book: k, start: start, end: end}
		nrev++
		end = start
		b = start - 1
		if b >= 0 {
			// The book of the previous section is whichever was optimal there.
			minC, arg := unusable*4, 0
			for kk := 0; kk < maxBooks; kk++ {
				if best[b][kk] < minC {
					minC, arg = best[b][kk], kk
				}
			}
			k = arg
		}
	}
	for i := nrev - 1; i >= 0; i-- {
		out = append(out, rev[i])
	}
	return out, total
}

// sectionLenBits is the exact size of the length field for a section of
// length bands.
func sectionLenBits(length, lenBits, escVal int) int {
	return (length/escVal + 1) * lenBits
}

// writeSectionLen writes a section length with the escape scheme.
func writeSectionLen(w *bitWriter, length, lenBits, escVal int) {
	for length >= escVal {
		w.write(uint32(escVal), uint(lenBits))
		length -= escVal
	}
	w.write(uint32(length), uint(lenBits))
}

func iabs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func nz(v int) int {
	if v != 0 {
		return 1
	}
	return 0
}
