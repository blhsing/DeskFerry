package aacenc

import "math"

// Mid/side stereo (ISO/IEC 14496-3 4.6.8.1). For each band the encoder may
// send M = (L+R)/2 and S = (L-R)/2 instead of L and R; the decoder rebuilds
// L = M+S and R = M-S. Quantization noise in M and S then lands in both
// output channels, so each may carry at most half the smaller of the two
// channel thresholds. A band is coded mid/side when that lowers its
// perceptual entropy (the bits it needs to stay under its thresholds):
// highly correlated channels, where S is nearly silent, gain the most.

func (f *frame) decideMS(left, right *chanState, limit int) {
	for i, b := range f.bands {
		if b.sfb >= limit {
			continue
		}
		peLR, peMS := 0.0, 0.0
		var tm [8]float64
		for k := 0; k < b.nwin; k++ {
			lo, hi := b.start+k*b.width, b.start+(k+1)*b.width
			eM, eS := 0.0, 0.0
			for j := lo; j < hi; j++ {
				m := (left.coef[j] + right.coef[j]) / 2
				s := (left.coef[j] - right.coef[j]) / 2
				eM += m * m
				eS += s * s
			}
			tL, tR := left.thr[i][k], right.thr[i][k]
			tm[k] = math.Min(tL, tR) / 2
			peLR += entropy(left.en[i][k], tL) + entropy(right.en[i][k], tR)
			peMS += entropy(eM, tm[k]) + entropy(eS, tm[k])
		}
		if peMS >= peLR {
			continue
		}
		f.ms[i] = true
		for j := b.start; j < b.end; j++ {
			l, r := left.coef[j], right.coef[j]
			left.coef[j], right.coef[j] = (l+r)/2, (l-r)/2
		}
		for k := 0; k < b.nwin; k++ {
			left.thr[i][k], right.thr[i][k] = tm[k], tm[k]
		}
	}
}

// entropy estimates the bits per coefficient pair needed to code energy e
// with noise thr (zero when the band is masked entirely).
func entropy(e, thr float64) float64 {
	if e <= thr {
		return 0
	}
	return math.Log2(e / thr)
}
