//go:build windows

package aacenc

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"

	"deskferry/internal/mfcodec"
)

// These tests check the bitstream against Windows' Media Foundation AAC
// decoder and compare quality with the Media Foundation AAC encoder.

// encodeOurs encodes s at bitrate with this package, feeding 10 ms chunks
// as live capture does, and returns the ADTS frames.
func encodeOurs(t testing.TB, s signal, bitrate int) [][]byte {
	t.Helper()
	enc, err := NewEncoder(s.rate, s.channels, bitrate)
	if err != nil {
		t.Fatal(err)
	}
	pcm := s.pcm()
	chunk := s.rate / 100 * s.channels
	var frames [][]byte
	for i := 0; i < len(pcm); i += chunk {
		out, err := enc.Encode(pcm[i:min(len(pcm), i+chunk)])
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, out...)
	}
	return append(frames, enc.Flush()...)
}

// encodeMF encodes s with the Media Foundation AAC encoder.
func encodeMF(t testing.TB, s signal, bitrate int) [][]byte {
	t.Helper()
	enc, err := mfcodec.NewAACEncoder(s.rate, s.channels, bitrate)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	pcm := s.pcm()
	chunk := s.rate / 100 * s.channels
	var adts []byte
	for i := 0; i < len(pcm); i += chunk {
		part := pcm[i:min(len(pcm), i+chunk)]
		raw := make([]byte, 2*len(part))
		for j, v := range part {
			binary.LittleEndian.PutUint16(raw[2*j:], uint16(v))
		}
		out, err := enc.Encode(raw)
		if err != nil {
			t.Fatal(err)
		}
		adts = append(adts, out...)
	}
	// Push the encoder's internal delay out with a little silence.
	out, err := enc.Encode(make([]byte, 4096*s.channels*2))
	if err != nil {
		t.Fatal(err)
	}
	adts = append(adts, out...)
	return splitADTS(t, adts)
}

// splitADTS splits a byte stream into ADTS frames, checking each header.
func splitADTS(t testing.TB, data []byte) [][]byte {
	t.Helper()
	var frames [][]byte
	for len(data) > 0 {
		if len(data) < 7 || data[0] != 0xFF || data[1]&0xF6 != 0xF0 {
			t.Fatalf("bad ADTS sync")
		}
		n := int(data[3]&3)<<11 | int(data[4])<<3 | int(data[5])>>5
		if n < 7 || n > len(data) {
			t.Fatalf("bad ADTS frame length %d", n)
		}
		frames = append(frames, data[:n])
		data = data[n:]
	}
	return frames
}

// decodeMF decodes ADTS frames with Media Foundation, one frame per call, and
// returns interleaved samples.
func decodeMF(t testing.TB, frames [][]byte, rate, channels int) []float64 {
	t.Helper()
	dec, err := mfcodec.NewAACDecoder(rate, channels)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	var out []float64
	for i, f := range frames {
		pcm, err := dec.Decode(f)
		if err != nil {
			t.Fatalf("frame %d of %d (%d bytes): %v", i, len(frames), len(f), err)
		}
		for j := 0; j+1 < len(pcm); j += 2 {
			out = append(out, float64(int16(binary.LittleEndian.Uint16(pcm[j:]))))
		}
	}
	return out
}

// TestDecodeAllConfigurations encodes a demanding mix (music, transients,
// speech) at every supported rate and channel count, at a low and a high
// bitrate (the highest the 6144-bit frame limit comfortably allows), and decodes it with Media Foundation: every frame must decode,
// the output must be the expected length and resemble the input.
func TestDecodeAllConfigurations(t *testing.T) {
	for _, rate := range []int{48000, 44100, 32000, 24000, 22050, 16000} {
		for _, channels := range []int{1, 2} {
			low := 32000 * channels
			high := min(128000*channels, 6144*channels*rate/1024*8/10)
			for _, bitrate := range []int{low, high} {
				name := fmt.Sprintf("%d Hz %d ch %d kbit/s", rate, channels, bitrate/1000)
				t.Run(name, func(t *testing.T) {
					sig := mixSignal(rate, channels, 3)
					frames := encodeOurs(t, sig, bitrate)
					wantFrames := (sig.frames()+1023)/1024 + 1
					if len(frames) != wantFrames {
						t.Fatalf("%d frames, want %d", len(frames), wantFrames)
					}
					for i, f := range frames {
						checkADTSHeader(t, f, rate, channels)
						if len(f)*8 > 6144*channels+56 {
							t.Fatalf("frame %d is %d bytes, over the decoder buffer", i, len(f))
						}
					}
					dec := decodeMF(t, frames, rate, channels)
					// Some Windows builds' decoders (Windows Server on the
					// release runner) hold back the last frame, so the stream
					// comes out one frame shorter; the delay is the same.
					got, want := len(dec)/channels, len(frames)*1024
					dropped := want - got
					if dropped != 0 && dropped != 1024 {
						t.Fatalf("decoded %d samples per channel, want %d (or one frame fewer)", got, want)
					}
					delay := findDelay(sig.data, dec, channels, 4096)
					if delay != 1024 {
						t.Errorf("decoded delay %d, want 1024", delay)
					}
					q := measure(sig, dec, 1024)
					t.Logf("SNR %.1f dB, segSNR %.1f dB, NMR %.1f dB, %.1f%% bands audible", q.snr, q.segSNR, q.nmr, 100*q.audible)
					if q.snr < 6 {
						t.Fatalf("SNR %.1f dB too low", q.snr)
					}
				})
			}
		}
	}
}

func checkADTSHeader(t *testing.T, f []byte, rate, channels int) {
	t.Helper()
	if f[0] != 0xFF || f[1] != 0xF1 {
		t.Fatalf("bad sync/ID/layer/protection: % x", f[:2])
	}
	if profile := f[2] >> 6; profile != 1 {
		t.Fatalf("profile %d, want 1 (LC)", profile)
	}
	idx := int(f[2]>>2) & 15
	rates := []int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000}
	if idx >= len(rates) || rates[idx] != rate {
		t.Fatalf("sampling index %d for %d Hz", idx, rate)
	}
	if ch := int(f[2]&1)<<2 | int(f[3]>>6); ch != channels {
		t.Fatalf("channel configuration %d, want %d", ch, channels)
	}
	if n := int(f[3]&3)<<11 | int(f[4])<<3 | int(f[5])>>5; n != len(f) {
		t.Fatalf("frame length field %d, frame is %d bytes", n, len(f))
	}
}

type qualityRow struct {
	name             string
	ours256, ours192 quality
	mf192            quality
}

// TestQualityVersusMediaFoundation compares this encoder at 256 and 192
// kbit/s with Media Foundation's encoder at 192 kbit/s, 48 kHz stereo.
func TestQualityVersusMediaFoundation(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	const rate, channels = 48000, 2
	sigs := testSignals(rate, channels, 4)
	sigs = append(sigs, windowsMedia(rate, channels, 6)...)
	var rows []qualityRow
	mfDelay := mediaFoundationDelay(t, rate, channels)
	run := func(s signal, frames [][]byte, delay int) quality {
		return measure(s, decodeMF(t, frames, rate, channels), delay)
	}
	for _, s := range sigs {
		rows = append(rows, qualityRow{
			name:    s.name,
			ours256: run(s, encodeOurs(t, s, 256000), 1024),
			ours192: run(s, encodeOurs(t, s, 192000), 1024),
			mf192:   run(s, encodeMF(t, s, 192000), mfDelay),
		})
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n%-28s | %-24s | %-24s | %-24s\n", "signal (48 kHz stereo)", "ours 256k SNR/seg/NMR", "ours 192k SNR/seg/NMR", "MF 192k SNR/seg/NMR")
	var sum [3]quality
	for _, r := range rows {
		fmt.Fprintf(&b, "%-28s | %5.1f %5.1f %6.1f %4.1f%% | %5.1f %5.1f %6.1f %4.1f%% | %5.1f %5.1f %6.1f %4.1f%%\n", r.name,
			r.ours256.snr, r.ours256.segSNR, r.ours256.nmr, 100*r.ours256.audible,
			r.ours192.snr, r.ours192.segSNR, r.ours192.nmr, 100*r.ours192.audible,
			r.mf192.snr, r.mf192.segSNR, r.mf192.nmr, 100*r.mf192.audible)
		for i, q := range []quality{r.ours256, r.ours192, r.mf192} {
			sum[i].snr += q.snr
			sum[i].segSNR += q.segSNR
			sum[i].nmr += q.nmr
			sum[i].audible += q.audible
		}
	}
	n := float64(len(rows))
	for i := range sum {
		sum[i].snr /= n
		sum[i].segSNR /= n
		sum[i].nmr /= n
		sum[i].audible /= n
	}
	fmt.Fprintf(&b, "%-28s | %5.1f %5.1f %6.1f %4.1f%% | %5.1f %5.1f %6.1f %4.1f%% | %5.1f %5.1f %6.1f %4.1f%%\n", "MEAN",
		sum[0].snr, sum[0].segSNR, sum[0].nmr, 100*sum[0].audible,
		sum[1].snr, sum[1].segSNR, sum[1].nmr, 100*sum[1].audible,
		sum[2].snr, sum[2].segSNR, sum[2].nmr, 100*sum[2].audible)
	t.Log(b.String())
	// Ours at 256k must be at least as good as MF at 192k on every mean
	// measure.
	ours256, ours192, mf := sum[0], sum[1], sum[2]
	if ours256.snr < mf.snr || ours256.segSNR < mf.segSNR || ours256.nmr > mf.nmr {
		t.Errorf("ours at 256k should match or beat MF at 192k")
	}
	// DeskFerry uses Media Foundation itself at 192k, and its encoder differs
	// between Windows builds, so ours at 192k is only reported.
	if ours192.snr < mf.snr-1.5 || ours192.segSNR < mf.segSNR-1.5 || ours192.nmr > mf.nmr {
		t.Logf("note: ours at 192k trails this Windows build's encoder at 192k")
	}
}

// mediaFoundationDelay measures the MF encoder+decoder delay on white noise,
// where the correlation peak is unambiguous.
func mediaFoundationDelay(t *testing.T, rate, channels int) int {
	noise := newSignal("delay probe", rate, channels, 1, func(_ float64, _ int, rng *rand.Rand) float64 {
		return rng.NormFloat64() * 3000
	})
	dec := decodeMF(t, encodeMF(t, noise, 192000), rate, channels)
	d := findDelay(noise.data, dec, channels, 8192)
	t.Logf("Media Foundation AAC delay: %d samples", d)
	return d
}

// TestLowTiers reports quality of the low-bitrate tiers.
func TestLowTiers(t *testing.T) {
	tiers := []struct{ rate, channels, bitrate int }{
		{32000, 2, 64000}, {24000, 2, 64000}, {24000, 1, 32000}, {22050, 1, 32000}, {48000, 2, 96000},
	}
	for _, tier := range tiers {
		var b strings.Builder
		sigs := testSignals(tier.rate, tier.channels, 3)
		sigs = append(sigs, windowsMedia(tier.rate, tier.channels, 3)...)
		for _, s := range sigs {
			dec := decodeMF(t, encodeOurs(t, s, tier.bitrate), tier.rate, tier.channels)
			q := measure(s, dec, 1024)
			fmt.Fprintf(&b, "  %-26s SNR %5.1f  segSNR %5.1f  NMR %6.1f  audible %5.1f%%\n", s.name, q.snr, q.segSNR, q.nmr, 100*q.audible)
		}
		t.Logf("%d Hz, %d ch, %d kbit/s:\n%s", tier.rate, tier.channels, tier.bitrate/1000, b.String())
	}
}

// TestPreEcho encodes an isolated click-like attack after near silence and
// measures the coding noise in the 20 ms before the attack, relative to the
// attack's energy. Long blocks alone would smear noise up to 2048 samples
// (43 ms) ahead of it.
func TestPreEcho(t *testing.T) {
	const rate, channels = 48000, 2
	onset := 3*1024 + 700 // mid-frame
	data := make([]float64, rate/2*channels)
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < rate/2; i++ {
		v := rng.NormFloat64() * 2 // near silence
		if i >= onset {
			d := float64(i-onset) / rate
			v += math.Exp(-d/0.02) * (rng.NormFloat64()*8000 + 10000*math.Sin(2*math.Pi*1500*d))
		}
		for c := 0; c < channels; c++ {
			data[i*channels+c] = v
		}
	}
	sig := signal{name: "attack", rate: rate, channels: channels, data: data}
	mfDelay := mediaFoundationDelay(t, rate, channels)
	preEcho := func(frames [][]byte, delay int) float64 {
		dec := decodeMF(t, frames, rate, channels)
		pre, att := 0.0, 0.0
		for i := onset - rate/50; i < onset-32; i++ {
			d := dec[(i+delay)*channels] - sig.data[i*channels]
			pre += d * d
		}
		for i := onset; i < onset+rate/50; i++ {
			att += sig.data[i*channels] * sig.data[i*channels]
		}
		return 10 * math.Log10(pre/att)
	}
	mf192 := preEcho(encodeMF(t, sig, 192000), mfDelay)
	for _, bitrate := range []int{256000, 192000, 128000} {
		ours := preEcho(encodeOurs(t, sig, bitrate), 1024)
		mf := mf192
		if bitrate != 192000 {
			mf = preEcho(encodeMF(t, sig, min(bitrate, 192000)), mfDelay)
		}
		t.Logf("%d kbit/s: pre-echo energy %.1f dB below the attack (MF at %d kbit/s: %.1f dB)",
			bitrate/1000, -ours, min(bitrate, 192000)/1000, -mf)
		// Media Foundation's encoder differs between Windows builds (the
		// release runner's Windows Server has less pre-echo at 128k than
		// Windows 10), so it is the yardstick only for 256k, the AAC tier
		// DeskFerry encodes itself above Media Foundation's 192k; every
		// bitrate must keep pre-echo well below the attack.
		if bitrate == 256000 && ours > mf192+1 {
			t.Errorf("256 kbit/s: more pre-echo than Media Foundation at 192 kbit/s")
		}
		if -ours < 35 {
			t.Errorf("%d kbit/s: pre-echo only %.1f dB below the attack", bitrate/1000, -ours)
		}
	}
}
