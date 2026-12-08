package aacenc

import (
	"math"
	"math/rand"
	"testing"
)

// directMDCT is the spec formula evaluated term by term.
func directMDCT(z []float64) []float64 {
	n := len(z)
	out := make([]float64, n/2)
	n0 := (float64(n)/2 + 1) / 2
	for k := range out {
		s := 0.0
		for i, v := range z {
			s += v * math.Cos(2*math.Pi/float64(n)*(float64(i)+n0)*(float64(k)+0.5))
		}
		out[k] = 2 * s
	}
	return out
}

// directIMDCT is the decoder's IMDCT (ISO/IEC 14496-3 4.6.11.3.1).
func directIMDCT(spec []float64) []float64 {
	n := 2 * len(spec)
	out := make([]float64, n)
	n0 := (float64(n)/2 + 1) / 2
	for i := range out {
		s := 0.0
		for k, v := range spec {
			s += v * math.Cos(2*math.Pi/float64(n)*(float64(i)+n0)*(float64(k)+0.5))
		}
		out[i] = 2 / float64(n) * s
	}
	return out
}

func TestMDCTMatchesFormula(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for _, n := range []int{256, 2048} {
		z := make([]float64, n)
		for i := range z {
			z[i] = rng.Float64()*2 - 1
		}
		got := make([]float64, n/2)
		newMDCT(n).transform(z, got)
		want := directMDCT(z)
		for k := range want {
			if math.Abs(got[k]-want[k]) > 1e-9*float64(n) {
				t.Fatalf("N=%d: X[%d] = %v, want %v", n, k, got[k], want[k])
			}
		}
	}
}

// TestPerfectReconstruction runs window sequences through the encoder's
// windows and MDCT and a reference decoder (IMDCT, window, overlap-add) and
// expects the input back, including the long/short transitions.
func TestPerfectReconstruction(t *testing.T) {
	for _, shape := range []int{shapeSine, shapeKBD} {
		windows := longWindows(shape)
		seqs := []int{onlyLong, longStart, eightShort, eightShort, longStop, onlyLong, longStart, eightShort, longStop}
		rng := rand.New(rand.NewSource(2))
		total := (len(seqs) + 1) * 1024
		x := make([]float64, total)
		for i := 1024; i < total-1024; i++ {
			x[i] = rng.Float64()*2000 - 1000
		}
		y := make([]float64, total+2048)
		long, short := newMDCT(2048), newMDCT(256)
		for f, seq := range seqs {
			block := x[f*1024 : f*1024+2048]
			if seq == eightShort {
				w := windows[eightShort]
				for win := 0; win < 8; win++ {
					z := make([]float64, 256)
					for i := range z {
						z[i] = block[shortStart+128*win+i] * w[i]
					}
					spec := make([]float64, 128)
					short.transform(z, spec)
					rec := directIMDCT(spec)
					for i := range rec {
						y[f*1024+shortStart+128*win+i] += rec[i] * w[i]
					}
				}
				continue
			}
			w := windows[seq]
			z := make([]float64, 2048)
			for i := range z {
				z[i] = block[i] * w[i]
			}
			spec := make([]float64, 1024)
			long.transform(z, spec)
			rec := directIMDCT(spec)
			for i := range rec {
				y[f*1024+i] += rec[i] * w[i]
			}
		}
		for i := 1024; i < len(seqs)*1024; i++ {
			if math.Abs(y[i]-x[i]) > 1e-6 {
				t.Fatalf("shape %d: sample %d = %v, want %v", shape, i, y[i], x[i])
			}
		}
	}
}
