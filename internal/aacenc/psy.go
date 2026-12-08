package aacenc

import "math"

// A simplified psychoacoustic model working directly on the MDCT spectrum,
// one window at a time:
//
//  1. band energies over the scalefactor bands;
//  2. spreading across bands with a two-slope spreading function in the Bark
//     domain (a masker masks 15 dB/Bark less per Bark above it and
//     30 dB/Bark below it);
//  3. a tonality estimate per band from the spectral flatness of the
//     neighbourhood, choosing between Johnston's tone-masking-noise offset
//     (14.5 + z dB) and noise-masking-tone offset (5.5 dB);
//  4. the absolute threshold of hearing, with full scale at 96 dB SPL;
//  5. pre-echo control for long blocks: the threshold may not rise more than
//     a set factor (3 dB at high bitrates) from one frame to the next;
//  6. at high bitrates a minimum signal-to-noise ratio per band, a safety
//     margin against the model's simplifications.
//
// The result is the allowed noise energy per band, which the quantizer uses
// to shape its noise, and the perceptual entropy, which steers how many bits
// a frame gets from the reservoir.

// bandLayout is the scalefactor band partition of one window length.
type bandLayout struct {
	offsets []int     // num+1 boundaries in coefficients
	num     int       // bands
	bark    []float64 // Bark value at each band centre
	ath     []float64 // absolute threshold energy per band
	spread  [][]float64
	spreadF []int // first band index of each spread row
}

func newBandLayout(offsets []uint16, sampleRate, window int) *bandLayout {
	l := &bandLayout{num: len(offsets) - 1}
	l.offsets = make([]int, len(offsets))
	for i, o := range offsets {
		l.offsets[i] = int(o)
	}
	binHz := float64(sampleRate) / 2 / float64(window)
	m := float64(window)
	fullScale := m * m * 32768 * 32768 // spectral energy of a full-scale sine
	l.bark = make([]float64, l.num)
	l.ath = make([]float64, l.num)
	for b := 0; b < l.num; b++ {
		lo, hi := float64(l.offsets[b])*binHz, float64(l.offsets[b+1])*binHz
		l.bark[b] = bark((lo + hi) / 2)
		minDB := math.Inf(1)
		for f := math.Max(lo, 20); f <= hi; f += math.Max(binHz, (hi-lo)/16) {
			minDB = math.Min(minDB, athDB(f))
		}
		if math.IsInf(minDB, 1) {
			minDB = athDB(math.Max(hi, 20))
		}
		l.ath[b] = fullScale * math.Pow(10, (minDB-96)/10)
	}
	// Spreading weights, kept only where they matter (> -60 dB).
	l.spread = make([][]float64, l.num)
	l.spreadF = make([]int, l.num)
	for b := 0; b < l.num; b++ { // maskee
		first, row := -1, []float64(nil)
		for j := 0; j < l.num; j++ { // masker
			dz := l.bark[b] - l.bark[j]
			var dB float64
			if dz >= 0 {
				dB = -15 * dz
			} else {
				dB = 30 * dz
			}
			if dB < -60 {
				if first >= 0 {
					break
				}
				continue
			}
			if first < 0 {
				first = j
			}
			row = append(row, math.Pow(10, dB/10))
		}
		l.spreadF[b], l.spread[b] = first, row
	}
	return l
}

// bark converts Hz to Bark (Zwicker & Terhardt).
func bark(f float64) float64 {
	return 13*math.Atan(0.00076*f) + 3.5*math.Atan((f/7500)*(f/7500))
}

// athDB is Terhardt's absolute threshold of hearing in dB SPL, capped at
// 40 dB: above about 15 kHz the formula climbs steeply and would discard
// content that younger listeners, or louder playback than assumed, reveal.
func athDB(f float64) float64 {
	k := f / 1000
	v := 3.64*math.Pow(k, -0.8) - 6.5*math.Exp(-0.6*(k-3.3)*(k-3.3)) + 1e-3*k*k*k*k
	return math.Min(v, 40)
}

// psyState is the per-channel memory of the model.
type psyState struct {
	prevThr   []float64 // long-block thresholds of the previous frame
	prevLong  bool
	riseLimit float64   // largest frame-to-frame threshold rise (2 = 3 dB)
	shortRise float64   // largest window-to-window threshold rise in short blocks
	shortThr  []float64 // last thresholds in the short band partition
	minSNR    float64   // threshold never above energy times this (0 = off)
}

// limitShortRise applies pre-echo control across the eight windows of a
// short block: the noise of a window spreads evenly over its 256 samples,
// so in the window holding an attack it would precede the onset, masked only
// by the quieter signal before it. Each window's threshold may therefore
// exceed the previous window's by at most st.shortRise (the first window is
// compared with the previous frame, see noteLong).
func limitShortRise(l *bandLayout, ana *[8]windowAnalysis, st *psyState) {
	if st.shortThr == nil {
		st.shortThr = make([]float64, l.num)
		for b := range st.shortThr {
			st.shortThr[b] = math.Inf(1)
		}
	}
	for w := 0; w < 8; w++ {
		thr := ana[w].thr
		for b := range thr {
			thr[b] = math.Max(l.ath[b], math.Min(thr[b], st.shortRise*st.shortThr[b]))
			st.shortThr[b] = thr[b]
		}
	}
}

// noteLong maps a long block's thresholds onto the short band partition
// (a short window's band holds 1/64 of the energy a long window's does), the
// reference for the first window of a following short block.
func noteLong(long, short *bandLayout, thr []float64, st *psyState) {
	if st.shortThr == nil {
		st.shortThr = make([]float64, short.num)
	}
	lb := 0
	for b := 0; b < short.num; b++ {
		lo, hi := short.offsets[b]*8, short.offsets[b+1]*8
		sum := 0.0
		for lb > 0 && long.offsets[lb] > lo {
			lb--
		}
		for j := lb; j < long.num && long.offsets[j] < hi; j++ {
			a, z := max(lo, long.offsets[j]), min(hi, long.offsets[j+1])
			if z > a {
				sum += thr[j] * float64(z-a) / float64(long.offsets[j+1]-long.offsets[j])
			}
		}
		st.shortThr[b] = sum / 64
	}
}

// windowAnalysis is the model's output for one window.
type windowAnalysis struct {
	energy []float64
	thr    []float64
}

// analyze computes energies and thresholds of spec (one window's
// coefficients) over layout l into out, and returns its perceptual entropy.
// long enables pre-echo control against st.
func analyze(l *bandLayout, spec []float64, out *windowAnalysis, st *psyState, long bool, maxBand int) float64 {
	n := l.num
	if cap(out.energy) < n {
		out.energy = make([]float64, n)
		out.thr = make([]float64, n)
	}
	out.energy, out.thr = out.energy[:n], out.thr[:n]
	e := out.energy
	var logSum [64]float64 // sum of log energies, for the flatness measure
	for b := 0; b < n; b++ {
		s, ls := 0.0, 0.0
		for _, x := range spec[l.offsets[b]:l.offsets[b+1]] {
			p := x * x
			s += p
			ls += math.Log(p + 1e-3)
		}
		e[b] = s
		logSum[b] = ls
	}
	pe := 0.0
	for b := 0; b < n; b++ {
		// Spread energy from neighbouring maskers.
		c := 0.0
		row := l.spread[b]
		for i, w := range row {
			c += w * e[l.spreadF[b]+i]
		}
		// Spectral flatness over the band and its neighbours (at least 16
		// coefficients), mapped to a tonality in [0, 1]: noise gives about
		// -5.5 dB in the MDCT domain, a pure tone far less.
		lo, hi := b, b+1
		for l.offsets[hi]-l.offsets[lo] < 16 && (lo > 0 || hi < n) {
			if lo > 0 {
				lo--
			}
			if hi < n && l.offsets[hi]-l.offsets[lo] < 16 {
				hi++
			}
		}
		sum, lsum := 0.0, 0.0
		for j := lo; j < hi; j++ {
			sum += e[j]
			lsum += logSum[j]
		}
		count := float64(l.offsets[hi] - l.offsets[lo])
		tonality := 0.0
		if sum > 0 {
			sfmDB := 10 / math.Ln10 * (lsum/count - math.Log(sum/count+1e-3))
			tonality = math.Min(1, math.Max(0, (-sfmDB-6)/19))
		}
		if !long {
			tonality *= 0.5 // short windows are too coarse to tell tones apart
		}
		smrDB := tonality*(14.5+l.bark[b]) + (1-tonality)*5.5
		thr := c * math.Pow(10, -smrDB/10)
		if long && st.prevLong && st.prevThr != nil {
			thr = math.Min(thr, st.riseLimit*st.prevThr[b])
		}
		if st.minSNR > 0 {
			thr = math.Min(thr, e[b]*st.minSNR)
		}
		thr = math.Max(thr, l.ath[b])
		out.thr[b] = thr
		if b < maxBand && e[b] > thr {
			pe += float64(l.offsets[b+1]-l.offsets[b]) * math.Log2(e[b]/thr) * 0.5
		}
	}
	if long {
		if st.prevThr == nil {
			st.prevThr = make([]float64, n)
		}
		copy(st.prevThr, out.thr)
	}
	st.prevLong = long
	return pe
}
