package aacenc

import "math"

// Quantization and rate control.
//
// AAC quantizes coefficient x in a band with scalefactor sf as
//
//	q = sign(x) * floor((|x| * 2^(-(sf-100)/4))^(3/4) + 0.4054)
//
// and the decoder reconstructs sign(q) * |q|^(4/3) * 2^((sf-100)/4).
// Linearizing the 4/3 power law, the noise energy this adds to a band is
// about (4/27) * A^1.5 * sum(sqrt|x|) with A = 2^((sf-100)/4). For each band
// the encoder therefore computes the scalefactor sf0 at which that estimate
// equals the psychoacoustic threshold, and codes every band at sf0 + offset
// with one offset per frame: a bisection finds the smallest offset (the
// finest quantization) whose exact Huffman-coded size fits the frame's bit
// budget. Noise thus stays at the same ratio to the masking threshold in
// every band, below it whenever the bitrate allows. A frame that reaches the
// encoder's quality target (noise a set margin under the threshold) with
// bits to spare stops there and leaves them in the reservoir for transients;
// it only goes finer when the reservoir is full and the bits would otherwise
// be padding.

const (
	sfOffset      = 100
	roundingBias  = 0.4054 // rounding offset that minimizes noise for Laplacian-like spectra
	noiseFormCoef = 4.0 / 27
)

// pow2q[sf] = 2^(-3(sf-100)/16), the quantizer's gain for scalefactor sf.
var pow2q [256]float64

func init() {
	for sf := range pow2q {
		pow2q[sf] = math.Pow(2, -3*float64(sf-sfOffset)/16)
	}
}

// band is one scalefactor band of one window group.
type band struct {
	group, sfb int
	start, end int // interleaved coefficient range (all windows of the group)
	width      int // coefficients per window
	win0, nwin int // first window and window count of the group
}

// chanState holds one channel's data for the frame being encoded.
type chanState struct {
	spec   [1024]float64     // MDCT output, window after window
	ana    [8]windowAnalysis // psychoacoustic results per window
	coef   [1024]float64     // coefficients in bitstream (group-interleaved) order
	xp     [1024]float64     // |coef|^(3/4)
	q      [1024]int32       // quantized coefficients
	thr    [][8]float64      // allowed noise per band and window of its group
	en     [][8]float64      // energy per band and window
	sf0    []int             // noise-shaping scalefactor (before the frame offset)
	sfMin  []int             // smallest scalefactor keeping |q| <= 8191
	silent []bool
	sf     []int
	maxAbs []int
	book   []int
	costs  [][maxBooks]int
	sects  [8][]section
	gain   int // global_gain
}

// frame holds the layout and stereo decisions of the frame being encoded.
type frame struct {
	seq       int
	layout    *bandLayout
	ngroups   int
	glen      [8]int
	bands     []band
	gstart    [9]int // first band index of each group
	ms        []bool // mid/side per band
	msPresent int    // ms_mask_present: 0 none, 1 per band, 2 all
	maxSfb    int
	fill      int // fill bytes to add
}

// setup builds the band list for the window sequence.
func (f *frame) setup(e *Encoder, seq int) {
	f.seq = seq
	f.bands = f.bands[:0]
	if seq != eightShort {
		f.layout = e.long
		f.ngroups = 1
		f.glen = [8]int{1}
	} else {
		f.layout = e.short
		var energy [8]float64
		for _, cs := range e.ch {
			for w := 0; w < 8; w++ {
				for _, x := range cs.spec[w*128 : (w+1)*128] {
					energy[w] += x * x
				}
			}
		}
		f.ngroups, f.glen = groupWindows(&energy)
	}
	l := f.layout
	pos, win := 0, 0
	for g := 0; g < f.ngroups; g++ {
		f.gstart[g] = len(f.bands)
		n := f.glen[g]
		for s := 0; s < l.num; s++ {
			width := l.offsets[s+1] - l.offsets[s]
			f.bands = append(f.bands, band{group: g, sfb: s, start: pos, end: pos + width*n,
				width: width, win0: win, nwin: n})
			pos += width * n
		}
		win += n
	}
	f.gstart[f.ngroups] = len(f.bands)
	nb := len(f.bands)
	if cap(f.ms) < nb {
		f.ms = make([]bool, nb)
	}
	f.ms = f.ms[:nb]
	for i := range f.ms {
		f.ms[i] = false
	}
	f.msPresent = 0
	for _, cs := range e.ch {
		cs.resize(nb)
	}
}

func (cs *chanState) resize(nb int) {
	if cap(cs.sf) < nb {
		cs.thr = make([][8]float64, nb)
		cs.en = make([][8]float64, nb)
		cs.sf0 = make([]int, nb)
		cs.sfMin = make([]int, nb)
		cs.silent = make([]bool, nb)
		cs.sf = make([]int, nb)
		cs.maxAbs = make([]int, nb)
		cs.book = make([]int, nb)
		cs.costs = make([][maxBooks]int, nb)
	}
	cs.thr, cs.en = cs.thr[:nb], cs.en[:nb]
	cs.sf0, cs.sfMin, cs.silent = cs.sf0[:nb], cs.sfMin[:nb], cs.silent[:nb]
	cs.sf, cs.maxAbs, cs.book, cs.costs = cs.sf[:nb], cs.maxAbs[:nb], cs.book[:nb], cs.costs[:nb]
}

// interleave copies the spectrum into bitstream order (for short windows:
// group by group, band by band, window by window) and gathers the
// per-window thresholds and energies of each band.
func (f *frame) interleave(cs *chanState) {
	l := f.layout
	for i, b := range f.bands {
		lo := l.offsets[b.sfb]
		for k := 0; k < b.nwin; k++ {
			w := b.win0 + k
			src := w*128 + lo
			if f.seq != eightShort {
				src = lo
			}
			copy(cs.coef[b.start+k*b.width:b.start+(k+1)*b.width], cs.spec[src:src+b.width])
			cs.thr[i][k] = cs.ana[w].thr[b.sfb]
			cs.en[i][k] = cs.ana[w].energy[b.sfb]
		}
	}
}

// prepare computes, for bands below limit, the noise-shaping scalefactor,
// the overflow limit and |x|^(3/4).
func (f *frame) prepare(cs *chanState, limit int) {
	for i, b := range f.bands {
		cs.silent[i] = true
		if b.sfb >= limit {
			for j := b.start; j < b.end; j++ {
				cs.xp[j] = 0
			}
			continue
		}
		ratio := math.Inf(1) // min over windows of threshold / sum(sqrt|x|)
		maxXP := 0.0
		for k := 0; k < b.nwin; k++ {
			s := 0.0
			for j := b.start + k*b.width; j < b.start+(k+1)*b.width; j++ {
				a := math.Abs(cs.coef[j])
				r := math.Sqrt(a)
				s += r
				xp := r * math.Sqrt(r) // |x|^(3/4)
				cs.xp[j] = xp
				maxXP = math.Max(maxXP, xp)
			}
			if s > 0 {
				ratio = math.Min(ratio, cs.thr[i][k]/s)
			}
		}
		if maxXP == 0 || math.IsInf(ratio, 1) {
			continue
		}
		cs.silent[i] = false
		sf0 := sfOffset + 8.0/3*math.Log2(ratio/noiseFormCoef)
		cs.sf0[i] = int(math.Round(math.Max(-1000, math.Min(1000, sf0))))
		// Smallest sf with maxXP * 2^(-3(sf-100)/16) + bias <= 8191.
		cs.sfMin[i] = int(math.Ceil(sfOffset - 16.0/3*math.Log2((maxQuant-roundingBias)/maxXP)))
	}
}

// quantize quantizes every band of cs at noise offset off. Scalefactors
// stay within 60 of the previous transmitted one, the largest step the
// scalefactor codebook carries.
func (f *frame) quantize(cs *chanState, off int) {
	prev := -1 // previous transmitted scalefactor
	for i, b := range f.bands {
		cs.maxAbs[i] = 0
		if cs.silent[i] {
			for j := b.start; j < b.end; j++ {
				cs.q[j] = 0
			}
			continue
		}
		sf := cs.sf0[i] + off
		if sf < cs.sfMin[i] {
			sf = cs.sfMin[i]
		}
		if prev >= 0 {
			if sf > prev+sfDelta {
				sf = prev + sfDelta
			} else if sf < prev-sfDelta {
				sf = prev - sfDelta
			}
		}
		sf = min(max(sf, 0), 255)
		g := pow2q[sf]
		m := 0
		for j := b.start; j < b.end; j++ {
			v := int32(cs.xp[j]*g + roundingBias)
			if v > maxQuant {
				v = maxQuant // only when the delta limit forced a too-fine sf
			}
			if cs.coef[j] < 0 {
				v = -v
			}
			cs.q[j] = v
			if a := iabs(int(v)); a > m {
				m = a
			}
		}
		cs.maxAbs[i] = m
		cs.sf[i] = sf
		if m > 0 {
			prev = sf
		}
	}
}

// lastBand returns the number of leading bands (per group) up to the last
// one with nonzero values.
func (f *frame) lastBand(cs *chanState) int {
	n := 0
	for i, b := range f.bands {
		if cs.maxAbs[i] > 0 && b.sfb+1 > n {
			n = b.sfb + 1
		}
	}
	return n
}

// lenFields returns the section length field size and escape value.
func (f *frame) lenFields() (int, int) {
	if f.seq == eightShort {
		return 3, 7
	}
	return 5, 31
}

// channelBits chooses codebooks and sections for cs (bands below f.maxSfb),
// fixes the scalefactors of bands that end up coded with a nonzero codebook,
// and returns the channel's bits for section data, scalefactors and spectral
// data, plus the 8-bit global gain and three 1-bit tool flags.
func (f *frame) channelBits(cs *chanState) int {
	lenBits, escVal := f.lenFields()
	bits := 8 + 3
	var costRows [64][maxBooks]int
	for g := 0; g < f.ngroups; g++ {
		first := f.gstart[g]
		for s := 0; s < f.maxSfb; s++ {
			i := first + s
			b := f.bands[i]
			bookCosts(cs.q[b.start:b.end], cs.maxAbs[i], &cs.costs[i])
			if cs.maxAbs[i] == 0 {
				for k := 1; k < maxBooks; k++ {
					cs.costs[i][k]++ // a coded zero band still sends a scalefactor
				}
			}
			costRows[s] = cs.costs[i]
		}
		cs.sects[g], _ = sectionize(costRows[:f.maxSfb], lenBits, escVal, cs.sects[g])
		for _, sec := range cs.sects[g] {
			bits += 4 + sectionLenBits(sec.end-sec.start, lenBits, escVal)
			for s := sec.start; s < sec.end; s++ {
				cs.book[first+s] = sec.book
				bits += cs.costs[first+s][sec.book]
				if cs.maxAbs[first+s] == 0 && sec.book != zeroHCB {
					bits-- // counted with the scalefactors below
				}
			}
		}
	}
	// Scalefactors, differentially coded in transmission order. A band
	// with only zeros that shares a section with coded bands repeats the
	// previous scalefactor (or the first real one), costing one bit.
	first := -1
	for g := 0; g < f.ngroups && first < 0; g++ {
		for s := 0; s < f.maxSfb; s++ {
			if i := f.gstart[g] + s; cs.maxAbs[i] > 0 {
				first = cs.sf[i]
				break
			}
		}
	}
	cs.gain = -1
	last := 0
	for g := 0; g < f.ngroups; g++ {
		for s := 0; s < f.maxSfb; s++ {
			i := f.gstart[g] + s
			if cs.book[i] == zeroHCB {
				continue
			}
			if cs.maxAbs[i] == 0 {
				if cs.gain < 0 {
					cs.sf[i] = first
				} else {
					cs.sf[i] = last
				}
			}
			if cs.gain < 0 {
				cs.gain = cs.sf[i]
				last = cs.gain
			}
			d := cs.sf[i] - last
			bits += int(scalefactorBits[d+sfDelta])
			last = cs.sf[i]
		}
	}
	if cs.gain < 0 {
		cs.gain = sfOffset
	}
	return bits
}

// frameBits quantizes all channels at offset off and returns the frame's
// total size in bits (ADTS header and byte alignment included).
func (f *frame) frameBits(e *Encoder, off int) int {
	f.maxSfb = 0
	for _, cs := range e.ch {
		f.quantize(cs, off)
		f.maxSfb = max(f.maxSfb, f.lastBand(cs))
	}
	bits := adtsHeaderBits + 3 + 4 // element id and instance tag
	icsInfo := 1 + 2 + 1 + 6 + 1
	if f.seq == eightShort {
		icsInfo = 1 + 2 + 1 + 4 + 7
	}
	bits += icsInfo
	if e.channels == 2 {
		bits += 1 + 2 // common_window, ms_mask_present
		f.msPresent = 0
		any, all := false, true
		for g := 0; g < f.ngroups; g++ {
			for s := 0; s < f.maxSfb; s++ {
				if f.ms[f.gstart[g]+s] {
					any = true
				} else {
					all = false
				}
			}
		}
		if any && all {
			f.msPresent = 2
		} else if any {
			f.msPresent = 1
			bits += f.ngroups * f.maxSfb
		}
	}
	for _, cs := range e.ch {
		bits += f.channelBits(cs)
	}
	bits += 3 // END
	return (bits + 7) &^ 7
}

// rateLoop quantizes the frame at the finest noise offset whose size fits
// the budget: hi bits at most, but when the target offset already fits, only
// what the target needs (at least lo), so the rest stays in the reservoir.
func (f *frame) rateLoop(e *Encoder, lo, hi, target int) int {
	budget := hi
	if b := f.frameBits(e, target); b < hi {
		budget = max(b, lo)
	}
	fine, coarse := -256, 256 // coarse codes nothing and always fits
	if f.frameBits(e, fine) <= budget {
		return fine
	}
	for coarse-fine > 1 {
		mid := (fine + coarse) / 2
		if f.frameBits(e, mid) <= budget {
			coarse = mid
		} else {
			fine = mid
		}
	}
	f.frameBits(e, coarse)
	return coarse
}
