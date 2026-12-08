package aacenc

import "math"

// The forward MDCT of ISO/IEC 14496-3 4.6.11 (the inverse of the decoder's
// IMDCT), for a window of N inputs and N/2 outputs:
//
//	X[k] = 2 * sum_{n=0}^{N-1} z[n] cos(2*pi/N * (n + n0) * (k + 1/2)),  n0 = (N/2 + 1)/2
//
// With this scaling the decoder's IMDCT (factor 2/N), windowing and
// overlap-add give back the input exactly for windows meeting the
// Princen-Bradley condition, so 16-bit PCM in means 16-bit PCM out.
//
// It is computed as a DCT-IV of the folded input (the MDCT of the quarters
// (a, b, c, d) equals the DCT-IV of (-c_r - d, a - b_r)), and the DCT-IV as
// an N/4-point complex FFT with pre- and post-twiddles.

type mdct struct {
	n      int // window length (2048 or 256)
	m      int // outputs (n/2)
	fft    *fft
	twRe   []float64 // exp(-i*pi*(8j+1)/(8m)), j < m/2
	twIm   []float64
	fold   []float64
	re, im []float64
}

func newMDCT(n int) *mdct {
	m := n / 2
	t := &mdct{n: n, m: m, fft: newFFT(m / 2),
		twRe: make([]float64, m/2), twIm: make([]float64, m/2),
		fold: make([]float64, m), re: make([]float64, m/2), im: make([]float64, m/2)}
	for j := 0; j < m/2; j++ {
		a := -math.Pi * float64(8*j+1) / float64(8*m)
		t.twRe[j], t.twIm[j] = math.Cos(a), math.Sin(a)
	}
	return t
}

// transform computes out[0:n/2] from the windowed input z[0:n].
func (t *mdct) transform(z, out []float64) {
	m, h := t.m, t.m/2
	v := t.fold
	for j := 0; j < h; j++ {
		v[j] = -z[3*h-1-j] - z[3*h+j] // -c_r - d
		v[h+j] = z[j] - z[m-1-j]      // a - b_r
	}
	for j := 0; j < h; j++ {
		a, b := v[2*j], v[m-1-2*j]
		c, s := t.twRe[j], t.twIm[j]
		t.re[j] = a*c - b*s
		t.im[j] = a*s + b*c
	}
	t.fft.forward(t.re, t.im)
	for k := 0; k < h; k++ {
		c, s := t.twRe[k], t.twIm[k]
		r := t.re[k]*c - t.im[k]*s
		i := t.re[k]*s + t.im[k]*c
		out[2*k] = 2 * r
		out[m-1-2*k] = -2 * i
	}
}

// fft is an in-place iterative radix-2 complex FFT, exp(-2*pi*i*n*k/N).
type fft struct {
	n      int
	rev    []int
	cosTab []float64
	sinTab []float64
}

func newFFT(n int) *fft {
	f := &fft{n: n, rev: make([]int, n), cosTab: make([]float64, n/2), sinTab: make([]float64, n/2)}
	bits := 0
	for 1<<bits < n {
		bits++
	}
	for i := 0; i < n; i++ {
		r := 0
		for b := 0; b < bits; b++ {
			if i&(1<<b) != 0 {
				r |= 1 << (bits - 1 - b)
			}
		}
		f.rev[i] = r
	}
	for i := 0; i < n/2; i++ {
		a := -2 * math.Pi * float64(i) / float64(n)
		f.cosTab[i], f.sinTab[i] = math.Cos(a), math.Sin(a)
	}
	return f
}

func (f *fft) forward(re, im []float64) {
	n := f.n
	for i, r := range f.rev {
		if i < r {
			re[i], re[r] = re[r], re[i]
			im[i], im[r] = im[r], im[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		half, step := size/2, n/size
		for start := 0; start < n; start += size {
			for j := 0; j < half; j++ {
				c, s := f.cosTab[j*step], f.sinTab[j*step]
				a, b := start+j, start+j+half
				tr := re[b]*c - im[b]*s
				ti := re[b]*s + im[b]*c
				re[b], im[b] = re[a]-tr, im[a]-ti
				re[a], im[a] = re[a]+tr, im[a]+ti
			}
		}
	}
}

// Window shapes (window_shape bit): 0 sine, 1 Kaiser-Bessel derived.
const (
	shapeSine = 0
	shapeKBD  = 1
)

// riseWindow returns the rising half (n/2 values) of a window of length n.
func riseWindow(shape, n int) []float64 {
	w := make([]float64, n/2)
	if shape == shapeSine {
		for i := range w {
			w[i] = math.Sin(math.Pi / float64(n) * (float64(i) + 0.5))
		}
		return w
	}
	// KBD (4.6.11.3.2): alpha 4 for long windows, 6 for short ones.
	alpha := 4.0
	if n == 256 {
		alpha = 6
	}
	kaiser := make([]float64, n/2+1)
	sum := 0.0
	for i := range kaiser {
		x := (float64(i) - float64(n)/4) / (float64(n) / 4)
		kaiser[i] = besselI0(math.Pi * alpha * math.Sqrt(math.Max(0, 1-x*x)))
		sum += kaiser[i]
	}
	acc := 0.0
	for i := range w {
		acc += kaiser[i]
		w[i] = math.Sqrt(acc / sum)
	}
	return w
}

// besselI0 is the zeroth-order modified Bessel function of the first kind.
func besselI0(x float64) float64 {
	sum, term := 1.0, 1.0
	for k := 1; k < 50; k++ {
		term *= (x / 2) / float64(k)
		sum += term * term
		if term*term < sum*1e-16 {
			break
		}
	}
	return sum
}
