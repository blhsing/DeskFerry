package aacenc

import (
	"encoding/binary"
	"errors"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Test signals and objective quality measures shared by the tests.

// signal is interleaved float PCM in 16-bit units.
type signal struct {
	name     string
	rate     int
	channels int
	data     []float64
}

func (s signal) frames() int { return len(s.data) / s.channels }

func (s signal) pcm() []int16 {
	out := make([]int16, len(s.data))
	for i, v := range s.data {
		out[i] = int16(math.Max(-32768, math.Min(32767, math.Round(v))))
	}
	return out
}

func newSignal(name string, rate, channels int, seconds float64, gen func(t float64, c int, rng *rand.Rand) float64) signal {
	n := int(seconds * float64(rate))
	s := signal{name: name, rate: rate, channels: channels, data: make([]float64, n*channels)}
	rng := rand.New(rand.NewSource(int64(len(name))))
	for i := 0; i < n; i++ {
		t := float64(i) / float64(rate)
		for c := 0; c < channels; c++ {
			s.data[i*channels+c] = gen(t, c, rng)
		}
	}
	return s
}

// testSignals returns the synthetic test set at rate and channels.
func testSignals(rate, channels int, seconds float64) []signal {
	nyq := float64(rate) / 2
	var sigs []signal
	sigs = append(sigs, newSignal("sine 1 kHz", rate, channels, seconds, func(t float64, c int, _ *rand.Rand) float64 {
		return 10000 * math.Sin(2*math.Pi*1000*t+float64(c))
	}))
	sigs = append(sigs, newSignal("sines 440+3k+9k", rate, channels, seconds, func(t float64, c int, _ *rand.Rand) float64 {
		return 6000*math.Sin(2*math.Pi*440*t) + 3000*math.Sin(2*math.Pi*3000*t+float64(c)) + 1500*math.Sin(2*math.Pi*9000*t)
	}))
	sigs = append(sigs, newSignal("log sweep", rate, channels, seconds, func(t float64, c int, _ *rand.Rand) float64 {
		f0, f1 := 50.0, math.Min(18000, nyq*0.9)
		k := math.Log(f1/f0) / seconds
		return 8000 * math.Sin(2*math.Pi*f0*(math.Exp(k*t)-1)/k)
	}))
	sigs = append(sigs, newSignal("white noise", rate, channels, seconds, func(t float64, c int, rng *rand.Rand) float64 {
		return rng.NormFloat64() * 3000
	}))
	pink := make([][7]float64, channels)
	sigs = append(sigs, newSignal("pink noise", rate, channels, seconds, func(t float64, c int, rng *rand.Rand) float64 {
		// Paul Kellet's pink filter.
		b := &pink[c]
		w := rng.NormFloat64()
		b[0] = 0.99886*b[0] + w*0.0555179
		b[1] = 0.99332*b[1] + w*0.0750759
		b[2] = 0.96900*b[2] + w*0.1538520
		b[3] = 0.86650*b[3] + w*0.3104856
		b[4] = 0.55000*b[4] + w*0.5329522
		b[5] = -0.7616*b[5] - w*0.0168980
		v := b[0] + b[1] + b[2] + b[3] + b[4] + b[5] + b[6] + w*0.5362
		b[6] = w * 0.115926
		return v * 1500
	}))
	sigs = append(sigs, newSignal("castanets", rate, channels, seconds, castanets))
	sigs = append(sigs, newSignal("speech-like", rate, channels, seconds, speechLike))
	sigs = append(sigs, newSignal("music-like", rate, channels, seconds, musicLike))
	return sigs
}

// castanets: sharp noise bursts with fast decay and a resonance, 4 per
// second, over near silence.
func castanets(t float64, c int, rng *rand.Rand) float64 {
	period := 0.25
	phase := math.Mod(t+0.013*float64(c), period)
	if phase < 0.0005 {
		return rng.NormFloat64() * 200 * phase / 0.0005
	}
	env := math.Exp(-(phase - 0.0005) / 0.006)
	return env*(rng.NormFloat64()*6000+12000*math.Sin(2*math.Pi*2300*phase)) + rng.NormFloat64()*3
}

// speechLike: a glottal-pulse-like harmonic series with a gliding pitch,
// shaped by three formants and amplitude-modulated at a syllable rate.
func speechLike(t float64, c int, rng *rand.Rand) float64 {
	f0 := 120 + 30*math.Sin(2*math.Pi*0.7*t)
	phase := 2 * math.Pi * (120*t - 30/(2*math.Pi*0.7)*math.Cos(2*math.Pi*0.7*t))
	formants := [3]float64{700 + 200*math.Sin(2*math.Pi*1.3*t), 1200 + 400*math.Sin(2*math.Pi*0.9*t), 2600}
	v := 0.0
	for h := 1; float64(h)*f0 < 7000; h++ {
		f := float64(h) * f0
		a := 0.0
		for i, fm := range formants {
			bw := 80.0 + 40*float64(i)
			a += 1 / (1 + ((f-fm)/bw)*((f-fm)/bw)) / float64(i+1)
		}
		v += a * math.Sin(float64(h)*phase) / math.Sqrt(float64(h))
	}
	syll := math.Max(0, math.Sin(2*math.Pi*4*t))
	fric := 0.0
	if math.Mod(t, 1.1) < 0.08 {
		fric = rng.NormFloat64() * 0.15 // a fricative
	}
	return 9000 * (v*syll*syll + fric)
}

// musicLike: a chord progression of plucked harmonic tones panned across
// the stereo field, a kick, hi-hats and a little reverb-like noise.
func musicLike(t float64, c int, rng *rand.Rand) float64 {
	notes := [][]float64{{261.6, 329.6, 392.0}, {220.0, 261.6, 329.6}, {174.6, 220.0, 261.6}, {196.0, 246.9, 293.7}}
	bar := int(t/0.5) % len(notes)
	tn := math.Mod(t, 0.5)
	v := 0.0
	for i, f := range notes[bar] {
		pan := 0.3 + 0.2*float64(i)
		if c == 1 {
			pan = 1 - pan
		}
		for h := 1; h <= 8; h++ {
			v += pan * math.Exp(-tn*float64(h)*3) * math.Sin(2*math.Pi*f*float64(h)*t) / float64(h)
		}
	}
	tb := math.Mod(t, 0.25)
	kick := math.Exp(-tb/0.05) * math.Sin(2*math.Pi*(50+80*math.Exp(-tb/0.02))*tb) * 1.5
	th := math.Mod(t+0.125, 0.25)
	hat := math.Exp(-th/0.01) * rng.NormFloat64() * 0.3
	return 5000 * (v*0.6 + kick + hat + rng.NormFloat64()*0.003)
}

// windowsMedia loads up to max WAV files from C:\Windows\Media converted to
// rate and channels, longest first.
func windowsMedia(rate, channels, max int) []signal {
	paths, _ := filepath.Glob(`C:\Windows\Media\*.wav`)
	type entry struct {
		path string
		size int64
	}
	var files []entry
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil {
			files = append(files, entry{p, st.Size()})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].size > files[j].size })
	var out []signal
	for _, f := range files {
		if len(out) >= max {
			break
		}
		s, err := readWAV(f.path)
		if err != nil {
			continue
		}
		s = s.convert(rate, channels)
		s.name = strings.TrimSuffix(filepath.Base(f.path), ".wav")
		out = append(out, s)
	}
	return out
}

// readWAV reads a 16-bit PCM WAV file.
func readWAV(path string) (signal, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return signal{}, err
	}
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return signal{}, errors.New("not a WAV file")
	}
	var s signal
	bits := 0
	for pos := 12; pos+8 <= len(data); {
		id := string(data[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(data[pos+4:]))
		body := data[pos+8 : min(len(data), pos+8+size)]
		switch id {
		case "fmt ":
			if len(body) < 16 {
				return s, errors.New("short fmt chunk")
			}
			format := binary.LittleEndian.Uint16(body)
			s.channels = int(binary.LittleEndian.Uint16(body[2:]))
			s.rate = int(binary.LittleEndian.Uint32(body[4:]))
			bits = int(binary.LittleEndian.Uint16(body[14:]))
			if (format != 1 && format != 0xFFFE) || bits != 16 {
				return s, errors.New("not 16-bit PCM")
			}
		case "data":
			if bits != 16 {
				return s, errors.New("data before fmt")
			}
			s.data = make([]float64, len(body)/2)
			for i := range s.data {
				s.data[i] = float64(int16(binary.LittleEndian.Uint16(body[2*i:])))
			}
		}
		pos += 8 + size + size&1
	}
	if s.data == nil || s.channels < 1 {
		return s, errors.New("no audio")
	}
	return s, nil
}

// convert mixes/duplicates channels and resamples linearly (adequate for
// test material; the comparison codecs all get the same converted input).
func (s signal) convert(rate, channels int) signal {
	n := s.frames()
	mono := make([][]float64, channels)
	for c := 0; c < channels; c++ {
		mono[c] = make([]float64, n)
		for i := 0; i < n; i++ {
			if s.channels == channels {
				mono[c][i] = s.data[i*s.channels+c]
			} else {
				sum := 0.0
				for k := 0; k < s.channels; k++ {
					sum += s.data[i*s.channels+k]
				}
				mono[c][i] = sum / float64(s.channels)
			}
		}
	}
	m := int(int64(n) * int64(rate) / int64(s.rate))
	out := signal{name: s.name, rate: rate, channels: channels, data: make([]float64, m*channels)}
	for i := 0; i < m; i++ {
		pos := float64(i) * float64(s.rate) / float64(rate)
		j := int(pos)
		frac := pos - float64(j)
		for c := 0; c < channels; c++ {
			a := mono[c][min(j, n-1)]
			b := mono[c][min(j+1, n-1)]
			out.data[i*channels+c] = a + (b-a)*frac
		}
	}
	return out
}

// quality holds objective measures of a decoded signal against its source.
type quality struct {
	snr     float64 // overall SNR, dB
	segSNR  float64 // mean SNR of 1024-sample segments (clamped to -10..80 dB)
	nmr     float64 // mean noise-to-mask ratio, dB (lower is better)
	audible float64 // fraction of band-frames with noise above the mask
	delay   int
}

// findDelay returns the offset d maximizing the correlation of
// decoded[d+i] with ref[i] (first channel), searching 0..maxDelay.
func findDelay(ref, dec []float64, channels, maxDelay int) int {
	n := len(ref) / channels
	start, length := n/4, min(n/2, 48000)
	best, bestD := math.Inf(-1), 0
	for d := 0; d <= maxDelay; d++ {
		if (start+length+d)*channels > len(dec) {
			break
		}
		s := 0.0
		for i := start; i < start+length; i++ {
			s += ref[i*channels] * dec[(i+d)*channels]
		}
		if s > best {
			best, bestD = s, d
		}
	}
	return bestD
}

// measure aligns dec with ref and computes the quality measures over the
// overlapping part, skipping the first and last 2048 samples.
func measure(ref signal, dec []float64, delay int) quality {
	ch := ref.channels
	n := ref.frames()
	if avail := len(dec)/ch - delay; avail < n {
		n = avail
	}
	q := quality{delay: delay}
	sig, noise := 0.0, 0.0
	var segs []float64
	const seg = 1024
	for s0 := 2048; s0+seg <= n-2048; s0 += seg {
		es, en := 0.0, 0.0
		for i := s0; i < s0+seg; i++ {
			for c := 0; c < ch; c++ {
				x := ref.data[i*ch+c]
				d := x - dec[(i+delay)*ch+c]
				es += x * x
				en += d * d
			}
		}
		sig += es
		noise += en
		if es > float64(seg*ch)*10*10 { // skip near-silent segments
			segs = append(segs, math.Max(-10, math.Min(80, 10*math.Log10((es+1e-9)/(en+1e-9)))))
		}
	}
	q.snr = 10 * math.Log10((sig+1e-9)/(noise+1e-9))
	for _, v := range segs {
		q.segSNR += v
	}
	if len(segs) > 0 {
		q.segSNR /= float64(len(segs))
	}
	q.nmr, q.audible = noiseToMask(ref, dec, delay, n)
	return q
}

// noiseToMask is a simple NMR indicator independent of the encoder's model:
// 2048-point Hann-windowed FFT frames (hop 1024) of the source and of the
// coding error, grouped into 1-Bark bands; the mask is the source's band
// energy spread with -25 dB/Bark (downward) and -10 dB/Bark (upward)
// slopes, lowered by 14 dB, floored at a fixed absolute threshold.
func noiseToMask(ref signal, dec []float64, delay, n int) (meanDB, audible float64) {
	const size = 2048
	f := newFFT(size)
	win := make([]float64, size)
	for i := range win {
		win[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/size)
	}
	binHz := float64(ref.rate) / size
	nb := int(bark(float64(ref.rate)/2)) + 1
	bandOf := make([]int, size/2)
	for k := range bandOf {
		bandOf[k] = int(bark(float64(k) * binHz))
	}
	re, im := make([]float64, size), make([]float64, size)
	ere, eim := make([]float64, size), make([]float64, size)
	sum, count, over := 0.0, 0, 0
	for s0 := 2048; s0+size <= n-2048; s0 += size / 2 {
		for c := 0; c < ref.channels; c++ {
			for i := 0; i < size; i++ {
				x := ref.data[(s0+i)*ref.channels+c]
				y := dec[(s0+i+delay)*ref.channels+c]
				re[i], im[i] = x*win[i], 0
				ere[i], eim[i] = (x-y)*win[i], 0
			}
			f.forward(re, im)
			f.forward(ere, eim)
			es := make([]float64, nb)
			en := make([]float64, nb)
			for k := 1; k < size/2; k++ {
				es[bandOf[k]] += re[k]*re[k] + im[k]*im[k]
				en[bandOf[k]] += ere[k]*ere[k] + eim[k]*eim[k]
			}
			// Absolute floor: a full-scale sine is about (32768*size/4)^2.
			floor := math.Pow(32768*size/4, 2) * math.Pow(10, -96.0/10)
			for b := 0; b < nb; b++ {
				mask := 0.0
				for j := 0; j < nb; j++ {
					dz := float64(b - j)
					var dB float64
					if dz >= 0 {
						dB = -10 * dz
					} else {
						dB = 25 * dz
					}
					mask += es[j] * math.Pow(10, dB/10)
				}
				mask = math.Max(mask*math.Pow(10, -14.0/10), floor)
				if es[b] < floor && en[b] < floor {
					continue
				}
				r := 10 * math.Log10((en[b]+1e-9)/mask)
				sum += r
				count++
				if r > 0 {
					over++
				}
			}
		}
	}
	if count == 0 {
		return -100, 0
	}
	return sum / float64(count), float64(over) / float64(count)
}
