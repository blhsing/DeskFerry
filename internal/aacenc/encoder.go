// Package aacenc is an AAC-LC (MPEG-4 audio object type 2) encoder written
// in Go, producing ADTS frames that Media Foundation, WebCodecs
// ("mp4a.40.2") and Android MediaCodec decode.
//
// It exists because the Windows Media Foundation AAC encoder only offers 96
// to 192 kbit/s at 44.1/48 kHz, while DeskFerry's adaptive audio wants a
// transparent 256 kbit/s tier and low tiers (64 kbit/s stereo, 32 kbit/s
// mono) at 22.05-32 kHz.
//
// Pipeline per 1024-sample frame and channel:
//
//   - block switching: a transient detector looks 576 samples ahead and
//     selects long or eight short windows (blockswitch.go);
//   - MDCT with Kaiser-Bessel derived windows (mdct.go);
//   - psychoacoustic model: allowed noise per scalefactor band (psy.go);
//   - mid/side stereo decided per band (stereo.go);
//   - quantization: per-band scalefactors that keep the quantization noise
//     at a fixed ratio to the masking threshold, with the ratio found by
//     bisection so the frame meets its bit budget; a bit reservoir lends
//     bits to demanding frames (quantize.go);
//   - noiseless coding with the spec's Huffman codebooks and optimal
//     sectioning (huffman.go), wrapped in ADTS headers.
//
// The stream is constant bitrate: frames that use less than their share
// fill the reservoir, and a full reservoir is drained with fill elements.
package aacenc

import (
	"errors"
	"fmt"
	"math"
)

const frameLen = 1024

// windowShape is the window used for every frame: Kaiser-Bessel derived
// windows measured better than sine windows at every tested bitrate (their
// stronger stop-band keeps loud tones from leaking quantization noise into
// distant bands).
const windowShape = shapeKBD

// Encoder encodes interleaved 16-bit PCM into ADTS AAC-LC frames. It is not
// safe for concurrent use.
type Encoder struct {
	rate, channels, bitrate int
	rateIndex               int

	shape     int // window_shape of every frame
	windows   [4][]float64
	mdctLong  *mdct
	mdctShort *mdct
	long      *bandLayout
	short     *bandLayout
	limLong   int // long bands inside the coded bandwidth
	limShort  int // short bands inside the coded bandwidth

	// in[c] holds channel c's samples starting at the first sample of the
	// next frame's 2048-sample block (one frame of history, then new input).
	in         [][]float64
	received   int64 // samples per channel accepted since the stream began
	produced   int64 // frames produced
	attackNext bool
	prevSeq    int

	psy    []psyState
	rc     rateControl
	target int // noise offset that is good enough; finer only to avoid padding
	fr     frame
	ch     []*chanState
	bw     bitWriter
	buf    []float64
}

// NewEncoder returns an encoder for sampleRate (48000, 44100, 32000, 24000,
// 22050 or 16000 Hz), 1 or 2 channels, and bitrate bits per second.
func NewEncoder(sampleRate, channels, bitrate int) (*Encoder, error) {
	index := -1
	for i, r := range []int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000} {
		if r == sampleRate {
			index = i
		}
	}
	if index < 3 {
		return nil, fmt.Errorf("aacenc: unsupported sample rate %d", sampleRate)
	}
	if channels != 1 && channels != 2 {
		return nil, fmt.Errorf("aacenc: unsupported channel count %d", channels)
	}
	// A raw frame may not exceed 6144 bits per channel; keep a margin for
	// the ADTS header and the reservoir.
	maxRate := 6144 * channels * sampleRate / frameLen * 9 / 10
	if bitrate < 8000*channels || bitrate > maxRate {
		return nil, fmt.Errorf("aacenc: bitrate %d out of range (%d-%d) for %d Hz, %d channels",
			bitrate, 8000*channels, maxRate, sampleRate, channels)
	}
	e := &Encoder{rate: sampleRate, channels: channels, bitrate: bitrate, rateIndex: index}
	e.shape = windowShape
	e.windows = longWindows(e.shape)
	e.mdctLong = newMDCT(2048)
	e.mdctShort = newMDCT(256)
	e.long = newBandLayout(swbOffsetLong[index], sampleRate, 1024)
	e.short = newBandLayout(swbOffsetShort[index], sampleRate, 128)
	cutoff := bandwidth(sampleRate, channels, bitrate)
	e.limLong = bandsBelow(e.long, cutoff/(float64(sampleRate)/2)*1024)
	e.limShort = bandsBelow(e.short, cutoff/(float64(sampleRate)/2)*128)
	e.psy = make([]psyState, channels)
	riseLimit := 2.0 // 3 dB, as in the ISO model, when bits are plentiful
	shortRise := 4.0
	if bitrate/channels < 64000 {
		riseLimit, shortRise = 4, 16
	}
	// Minimum SNR per band: 0 at low bitrates, rising to 15 dB at 96 kbit/s
	// per channel.
	minSNRdB := math.Max(0, math.Min(15, (float64(bitrate/channels)-48000)/3200))
	for c := range e.psy {
		e.psy[c].riseLimit = riseLimit
		e.psy[c].shortRise = shortRise
		if minSNRdB > 0 {
			e.psy[c].minSNR = math.Pow(10, -minSNRdB/10)
		}
	}
	// Quality target: noise this far below the masking threshold is enough,
	// so easy frames leave their spare bits in the reservoir for hard ones.
	// One scalefactor step changes the noise by about 1.13 dB.
	marginDB := math.Max(0, math.Min(12, (float64(bitrate/channels)-32000)/8000))
	e.target = -int(math.Round(marginDB / 1.13))
	e.ch = make([]*chanState, channels)
	for c := range e.ch {
		e.ch[c] = &chanState{}
	}
	e.buf = make([]float64, blockLen)
	e.rc.init(bitrate, sampleRate, channels)
	e.reset()
	return e, nil
}

// reset starts a new stream.
func (e *Encoder) reset() {
	e.in = make([][]float64, e.channels)
	for c := range e.in {
		e.in[c] = make([]float64, frameLen, 4*frameLen) // the first block's history is silence
	}
	e.received, e.produced = 0, 0
	e.attackNext, e.prevSeq = false, onlyLong
	for c := range e.psy {
		e.psy[c].prevThr, e.psy[c].prevLong, e.psy[c].shortThr = nil, false, nil
	}
	e.rc.reset()
}

// bandwidth returns the audio bandwidth coded at this bitrate: narrower at
// low bitrates so the remaining bands get enough bits.
func bandwidth(rate, channels, bitrate int) float64 {
	per := float64(bitrate) / float64(channels) / 1000
	if channels == 2 {
		per *= 1.15 // mid/side coding saves bits
	}
	points := [][2]float64{{8, 4000}, {16, 5500}, {24, 7500}, {32, 9500}, {48, 13500},
		{64, 16000}, {80, 17500}, {96, 19500}, {110, 24000}}
	hz := points[len(points)-1][1]
	for i := 1; i < len(points); i++ {
		if per <= points[i][0] {
			a, b := points[i-1], points[i]
			t := math.Max(0, (per-a[0])/(b[0]-a[0]))
			hz = a[1] + t*(b[1]-a[1])
			break
		}
	}
	if per < 110 {
		hz = math.Min(hz, 0.46*float64(rate))
	}
	return math.Min(hz, float64(rate)/2)
}

// bandsBelow counts the bands starting below bin.
func bandsBelow(l *bandLayout, bin float64) int {
	n := 0
	for n < l.num && float64(l.offsets[n]) < bin {
		n++
	}
	return n
}

// Delay is the number of silent samples the decoded stream starts with: input
// sample i comes out of a standard decoder as output sample i + Delay().
func (e *Encoder) Delay() int { return frameLen }

// Encode accepts interleaved PCM (any length, a whole number of sample frames
// across channels) and returns the ADTS frames completed so far, one per
// 1024 samples once 576 samples of lookahead are available.
func (e *Encoder) Encode(pcm []int16) ([][]byte, error) {
	if len(pcm)%e.channels != 0 {
		return nil, errors.New("aacenc: PCM length is not a multiple of the channel count")
	}
	n := len(pcm) / e.channels
	for c := 0; c < e.channels; c++ {
		buf := e.in[c]
		for i := 0; i < n; i++ {
			buf = append(buf, float64(pcm[i*e.channels+c]))
		}
		e.in[c] = buf
	}
	e.received += int64(n)
	return e.drain(), nil
}

// Flush pads the stream with silence so that every sample accepted so far is
// decodable, returns the last frames, and resets the encoder for a new
// stream.
func (e *Encoder) Flush() [][]byte {
	// Frames needed so the decoder outputs Delay() + received samples.
	total := (e.received+frameLen-1)/frameLen + 1
	var out [][]byte
	for e.produced < total {
		need := 2*frameLen + lookahead
		for c := range e.in {
			for len(e.in[c]) < need {
				e.in[c] = append(e.in[c], 0)
			}
		}
		out = append(out, e.drain()...)
	}
	e.reset()
	return out
}

// drain encodes every frame whose block and lookahead are buffered.
func (e *Encoder) drain() [][]byte {
	var out [][]byte
	for len(e.in[0]) >= 2*frameLen+lookahead {
		out = append(out, e.encodeFrame())
		for c := range e.in {
			n := copy(e.in[c], e.in[c][frameLen:])
			e.in[c] = e.in[c][:n]
		}
		e.produced++
	}
	return out
}

// encodeFrame encodes the block at the front of the input buffers.
func (e *Encoder) encodeFrame() []byte {
	attackNow := e.attackNext
	e.attackNext = false
	for c := range e.in {
		if detectAttack(e.in[c], frameLen) {
			e.attackNext = true
		}
	}
	seq := nextSequence(e.prevSeq, attackNow, e.attackNext)
	e.prevSeq = seq

	// Transform and analyze each channel.
	pe := 0.0
	for c, cs := range e.ch {
		e.transform(e.in[c], seq, cs.spec[:])
		pe += e.analyzeChannel(c, seq)
	}
	e.fr.setup(e, seq)
	for _, cs := range e.ch {
		e.fr.interleave(cs)
	}
	if e.channels == 2 {
		e.fr.decideMS(e.ch[0], e.ch[1], e.limits())
	}
	for _, cs := range e.ch {
		e.fr.prepare(cs, e.limits())
	}
	lo, hi := e.rc.budget(pe, seq == eightShort)
	target := e.target
	if seq == eightShort {
		// The noise of a short window spreads evenly over its 256 samples,
		// ahead of the attack it holds: aim lower when bits allow.
		target -= 6
	}
	e.fr.rateLoop(e, lo, hi, target)
	return e.writeFrame()
}

func (e *Encoder) limits() int {
	if e.fr.seq == eightShort {
		return e.limShort
	}
	return e.limLong
}

// transform windows the 2048-sample block and computes its MDCT: 1024 long
// coefficients, or eight windows of 128 stored one after another.
func (e *Encoder) transform(block []float64, seq int, spec []float64) {
	if seq == eightShort {
		w := e.windows[eightShort]
		z := e.buf[:256]
		for win := 0; win < 8; win++ {
			start := shortStart + 128*win
			for i := 0; i < 256; i++ {
				z[i] = block[start+i] * w[i]
			}
			e.mdctShort.transform(z, spec[win*128:(win+1)*128])
		}
		return
	}
	w := e.windows[seq]
	z := e.buf
	for i := 0; i < blockLen; i++ {
		z[i] = block[i] * w[i]
	}
	e.mdctLong.transform(z, spec[:1024])
}

// analyzeChannel runs the psychoacoustic model over channel c's spectrum.
func (e *Encoder) analyzeChannel(c int, seq int) float64 {
	cs := e.ch[c]
	if seq != eightShort {
		pe := analyze(e.long, cs.spec[:], &cs.ana[0], &e.psy[c], true, e.limLong)
		return pe
	}
	pe := 0.0
	for w := 0; w < 8; w++ {
		pe += analyze(e.short, cs.spec[w*128:(w+1)*128], &cs.ana[w], &e.psy[c], false, e.limShort)
	}
	return pe
}

// rateControl spreads the bitrate over frames with a bit reservoir.
type rateControl struct {
	mean      float64 // average bits per frame, ADTS header included
	reservoir float64 // bits saved by earlier frames, 0..max
	max       float64
	maxFrame  float64 // largest frame the decoder buffer accepts
	peAvg     float64
}

func (r *rateControl) init(bitrate, rate, channels int) {
	r.mean = float64(bitrate) * frameLen / float64(rate)
	r.maxFrame = float64(6144*channels) + adtsHeaderBits
	// Keep the reservoir under 1/8 s of audio so the rate stays within a
	// few percent over any few seconds.
	r.max = math.Max(0, math.Min(r.maxFrame-r.mean, float64(bitrate)/8))
}

func (r *rateControl) reset() {
	r.reservoir, r.peAvg = 0, 0
}

// budget returns the range of bits the frame may use: at most hi, its share
// by perceptual entropy as far as the reservoir allows, and at least lo, the
// bits that would otherwise overflow the reservoir and be wasted as padding.
func (r *rateControl) budget(pe float64, short bool) (lo, hi int) {
	if r.peAvg == 0 {
		r.peAvg = pe + 1
	}
	f := math.Min(3, math.Max(0.5, (pe+1)/r.peAvg))
	r.peAvg = 0.9*r.peAvg + 0.1*(pe+1)
	desired := r.mean * (1 + 0.5*(f-1))
	if short {
		desired *= 1.25
	}
	// Steer the reservoir towards half full.
	desired += 0.3 * (r.reservoir - 0.5*r.max)
	b := math.Min(desired, r.mean+r.reservoir)
	b = math.Min(b, r.maxFrame)
	b = math.Max(b, math.Min(r.mean*0.4, r.mean+r.reservoir))
	floor := math.Min(b, math.Max(0, r.mean+r.reservoir-r.max))
	return int(floor), int(b)
}

// commit records a frame of used bits and returns how many fill bytes must
// be added to keep the rate constant.
func (r *rateControl) commit(used int) int {
	r.reservoir += r.mean - float64(used)
	if r.reservoir <= r.max {
		return 0
	}
	fill := int(math.Ceil((r.reservoir - r.max) / 8))
	r.reservoir -= float64(fill * 8)
	return fill
}
