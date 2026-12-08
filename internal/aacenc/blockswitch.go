package aacenc

// Window sequences (ISO/IEC 14496-3 Table 4.112) and block switching.
//
// Each frame transforms a 2048-sample block: the previous 1024 input samples
// and the current 1024. An EIGHT_SHORT_SEQUENCE frame instead transforms
// eight overlapping 256-sample windows covering block positions 448..1600,
// so a transient there spreads its quantization noise over at most 256
// samples (about 5 ms at 48 kHz) instead of 2048 (pre-echo). Long frames
// next to a short frame use the LONG_START / LONG_STOP transition windows so
// the overlapping halves still cancel each other's aliasing.

const (
	onlyLong   = 0
	longStart  = 1
	eightShort = 2
	longStop   = 3
)

// Block switching needs to know whether the frame after the current one is
// short (the current one then becomes LONG_START), so the encoder holds
// lookahead samples: the short windows of the next frame reach 576 samples
// past the current block.
const (
	blockLen       = 2048
	shortStart     = 448 // first block position covered by short windows
	shortEnd       = 1600
	lookahead      = shortEnd - 1024 // samples needed past the current block
	subBlock       = 64              // transient detector resolution
	attackHistory  = 8               // sub-blocks averaged before each one
	attackRatio    = 10.0            // energy jump (10 dB) that counts as an attack
	attackMinPower = 30.0 * 30.0     // ignore attacks quieter than this RMS (high-passed)
)

// detectAttack reports a transient in block positions [shortStart, shortEnd)
// of the frame whose block starts at buf[block]; buf must also hold the
// attackHistory sub-blocks (plus one sample) before shortStart. It looks at the energy of
// the first difference (a gentle high-pass that ignores bass and DC) in
// 64-sample sub-blocks and flags one that jumps above the mean of the
// preceding sub-blocks.
func detectAttack(buf []float64, block int) bool {
	first := block + shortStart - attackHistory*subBlock
	nsub := (block + shortEnd - first) / subBlock
	var energy [32]float64
	for i := 0; i < nsub; i++ {
		start := first + i*subBlock
		e := 0.0
		prev := buf[start-1]
		for _, x := range buf[start : start+subBlock] {
			d := x - prev
			e += d * d
			prev = x
		}
		energy[i] = e
	}
	for i := attackHistory; i < nsub; i++ {
		mean := 0.0
		for _, e := range energy[i-attackHistory : i] {
			mean += e
		}
		mean /= attackHistory
		if energy[i] > attackRatio*mean && energy[i] > attackMinPower*subBlock {
			return true
		}
	}
	return false
}

// nextSequence picks the window sequence of the current frame from the
// previous sequence and the attack flags of the current and next frames.
func nextSequence(prev int, attackNow, attackNext bool) int {
	switch {
	case attackNow:
		return eightShort // the previous frame was made LONG_START or short
	case attackNext:
		if prev == eightShort {
			return eightShort // a long frame cannot sit between two short ones
		}
		return longStart
	case prev == eightShort:
		return longStop
	}
	return onlyLong
}

// longWindows builds the 2048-point windows of the three long sequences
// for one window shape.
func longWindows(shape int) (window [4][]float64) {
	lr := riseWindow(shape, 2048)
	sr := riseWindow(shape, 256)
	for _, seq := range []int{onlyLong, longStart, longStop} {
		w := make([]float64, blockLen)
		// Left half.
		if seq == longStop {
			for i := 0; i < 128; i++ {
				w[shortStart+i] = sr[i]
			}
			for i := shortStart + 128; i < 1024; i++ {
				w[i] = 1
			}
		} else {
			copy(w, lr)
		}
		// Right half.
		if seq == longStart {
			for i := 1024; i < shortEnd-128; i++ {
				w[i] = 1
			}
			for i := 0; i < 128; i++ {
				w[shortEnd-128+i] = sr[127-i]
			}
		} else {
			for i := 0; i < 1024; i++ {
				w[1024+i] = lr[1023-i]
			}
		}
		window[seq] = w
	}
	short := make([]float64, 256)
	for i := 0; i < 128; i++ {
		short[i], short[255-i] = sr[i], sr[i]
	}
	window[eightShort] = short
	return window
}

// groupWindows partitions the eight short windows into groups that share
// scalefactors, from each window's energy: a window starts a new group when
// its energy differs from the group's first window by more than 9 dB, so the
// attack window and the quiet ones before it get their own scalefactors.
// It returns the number of groups and each group's window count.
func groupWindows(energy *[8]float64) (int, [8]int) {
	var lens [8]int
	n := 0
	ref := -1.0
	for w := 0; w < 8; w++ {
		e := energy[w] + 1
		if ref < 0 || e > 8*ref || e*8 < ref {
			n++
			ref = e
		}
		lens[n-1]++
	}
	return n, lens
}
