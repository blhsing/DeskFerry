package screenview

import (
	"encoding/binary"
	"math"
	"testing"
)

// sweepAt is a sine whose pitch glides between 300 and 900 Hz and back every
// 4 seconds; it never repeats within that, so where played sound sits in it
// is known to a fraction of a sample.
func sweepAt(frame float64) float64 {
	t := frame / 48000
	return 9000 * math.Sin(2*math.Pi*600*t-1200*math.Cos(math.Pi*t/2))
}

// sweepPosition returns where played[start:start+length] (mono) sits in the
// sweep, searching within span frames of guess, to a fraction of a frame, and
// the ratio of tone to everything else there in dB.
func sweepPosition(played []float64, start, length int, guess float64, span int) (float64, float64) {
	score := func(offset float64) (corr, snr float64) {
		var pr, rr, pp float64
		for i := start; i < start+length; i++ {
			r := sweepAt(float64(i) + offset)
			pr += played[i] * r
			rr += r * r
			pp += played[i] * played[i]
		}
		gain := pr / rr
		return pr / math.Sqrt(rr*pp+1e-9), 10 * math.Log10(gain*pr/math.Max(pp-gain*pr, 1e-9))
	}
	best, bestCorr := guess, math.Inf(-1)
	for k := -span; k <= span; k++ {
		if c, _ := score(guess + float64(k)); c > bestCorr {
			best, bestCorr = guess+float64(k), c
		}
	}
	lo, hi := best-1, best+1
	for range 25 {
		a, b := hi-(hi-lo)*0.618, lo+(hi-lo)*0.618
		ca, _ := score(a)
		cb, _ := score(b)
		if ca > cb {
			hi = b
		} else {
			lo = a
		}
	}
	_, snr := score((lo + hi) / 2)
	return (lo + hi) / 2, snr
}

// sweepPCM returns 48 kHz stereo PCM of the sweep from frame start.
func sweepPCM(start, frames int) []byte {
	pcm := make([]byte, frames*4)
	for i := range frames {
		v := uint16(int16(math.Round(sweepAt(float64(start + i)))))
		binary.LittleEndian.PutUint16(pcm[4*i:], v)
		binary.LittleEndian.PutUint16(pcm[4*i+2:], v)
	}
	return pcm
}

// sweepMoves follows where played sound (48 kHz stereo) sits in the sweep,
// every 10 ms from frame from, and returns the largest move between
// neighbouring measurements, where it was, and the number of measurements.
func sweepMoves(t *testing.T, played []int16, from int) (worst float64, worstAt int) {
	t.Helper()
	mono := monoMix(played)
	const window, hop = 2400, 480
	if len(mono) < from+window {
		t.Fatalf("only %d frames played", len(mono))
	}
	position := sweepLocate(mono, from, window)
	for at := from; at+window <= len(mono); at += hop {
		next, snr := sweepPosition(mono, at, window, position, 8)
		if snr < 10 {
			next, snr = sweepPosition(mono, at, window, sweepLocate(mono, at, window), 4)
		}
		if move := math.Abs(next - position); move > worst {
			worst, worstAt = move, at
		}
		if math.Abs(next-position) > 4 {
			t.Logf("at frame %d (%.2f s) the sound moved %+.2f frames (%.1f dB)", at, float64(at)/48000, next-position, snr)
		}
		position = next
	}
	return worst, worstAt
}

// sweepLocate finds where mono[start:start+length] sits in the sweep by a
// coarse search over its whole 4-second period, refined to a fraction of a
// frame; positions are relative to frame 0 of mono.
func sweepLocate(mono []float64, start, length int) float64 {
	best, bestCorr := 0, math.Inf(-1)
	for offset := 0; offset < 4*48000; offset += 4 {
		var pr, rr, pp float64
		for i := start; i < start+length; i += 4 {
			r := sweepAt(float64(i + offset))
			pr += mono[i] * r
			rr += r * r
			pp += mono[i] * mono[i]
		}
		if c := pr / math.Sqrt(rr*pp+1e-9); c > bestCorr {
			best, bestCorr = offset, c
		}
	}
	position, _ := sweepPosition(mono, start, length, float64(best), 4)
	return position
}
