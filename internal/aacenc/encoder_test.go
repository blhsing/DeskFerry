package aacenc

import (
	"fmt"
	"math"
	"testing"
)

// encodeAll encodes s in 10 ms chunks and flushes.
func encodeAll(t testing.TB, s signal, bitrate int) [][]byte {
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

// program is a varied test programme: music, castanets, speech, noise and
// silence, so the reservoir sees both demanding and idle stretches.
func program(rate, channels int) signal {
	out := signal{name: "program", rate: rate, channels: channels}
	for _, s := range testSignals(rate, channels, 2) {
		switch s.name {
		case "music-like", "castanets", "speech-like", "white noise", "sines 440+3k+9k":
			out.data = append(out.data, s.data...)
		}
	}
	out.data = append(out.data, make([]float64, rate*channels)...) // 1 s of silence
	return out
}

var tiers = []struct{ rate, channels, bitrate int }{
	{48000, 2, 256000}, {48000, 2, 192000}, {48000, 2, 128000}, {44100, 2, 256000},
	{32000, 2, 64000}, {24000, 2, 64000}, {24000, 1, 32000}, {22050, 1, 32000}, {48000, 1, 96000},
}

// TestBitrateAccuracy checks the stream is constant bitrate: the whole
// stream and every 3-second window are within 5% of the target.
func TestBitrateAccuracy(t *testing.T) {
	for _, tier := range tiers {
		s := program(tier.rate, tier.channels)
		frames := encodeAll(t, s, tier.bitrate)
		perFrame := func(bytes int, n int) float64 {
			return float64(bytes*8) / float64(n) * float64(tier.rate) / frameLen
		}
		total := 0
		for _, f := range frames {
			total += len(f)
		}
		overall := perFrame(total, len(frames))
		win := 3 * tier.rate / frameLen
		worst := 0.0
		for i := 0; i+win <= len(frames); i += win / 4 {
			bytes := 0
			for _, f := range frames[i : i+win] {
				bytes += len(f)
			}
			dev := perFrame(bytes, win)/float64(tier.bitrate) - 1
			if math.Abs(dev) > math.Abs(worst) {
				worst = dev
			}
		}
		t.Logf("%d Hz %d ch %d kbit/s: overall %.1f kbit/s (%+.2f%%), worst 3 s window %+.2f%%",
			tier.rate, tier.channels, tier.bitrate/1000, overall/1000, 100*(overall/float64(tier.bitrate)-1), 100*worst)
		if math.Abs(overall/float64(tier.bitrate)-1) > 0.05 || math.Abs(worst) > 0.05 {
			t.Errorf("bitrate off by more than 5%%")
		}
	}
}

// TestReferenceDecoder decodes every tier with the in-test reference decoder
// (platform independent) and checks the reconstruction.
func TestReferenceDecoder(t *testing.T) {
	for _, tier := range tiers {
		t.Run(fmt.Sprintf("%d_%d_%d", tier.rate, tier.channels, tier.bitrate), func(t *testing.T) {
			s := mixSignal(tier.rate, tier.channels, 1.5)
			frames := encodeAll(t, s, tier.bitrate)
			idx := map[int]int{48000: 3, 44100: 4, 32000: 5, 24000: 6, 22050: 7}[tier.rate]
			d := newRefDecoder(idx, tier.channels)
			var dec []float64
			for i, f := range frames {
				pcm, err := d.decode(f)
				if err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
				dec = append(dec, pcm...)
			}
			q := measure(s, dec, 1024)
			t.Logf("SNR %.1f dB, segSNR %.1f dB", q.snr, q.segSNR)
			if q.snr < 6 {
				t.Fatalf("SNR %.1f dB", q.snr)
			}
		})
	}
}

// mixSignal concatenates music, castanets and speech segments.
func mixSignal(rate, channels int, seconds float64) signal {
	out := signal{name: "mix", rate: rate, channels: channels}
	for _, s := range testSignals(rate, channels, seconds/3) {
		switch s.name {
		case "music-like", "castanets", "speech-like":
			out.data = append(out.data, s.data...)
		}
	}
	return out
}

// TestStreaming checks frame counts, Delay, odd chunk sizes and reuse
// after Flush.
func TestStreaming(t *testing.T) {
	enc, err := NewEncoder(48000, 2, 128000)
	if err != nil {
		t.Fatal(err)
	}
	if enc.Delay() != 1024 {
		t.Fatalf("Delay %d", enc.Delay())
	}
	for round := 0; round < 2; round++ {
		pcm := make([]int16, 2*5000)
		got := 0
		for i := 0; i < len(pcm); i += 2 * 333 {
			out, err := enc.Encode(pcm[i:min(len(pcm), i+2*333)])
			if err != nil {
				t.Fatal(err)
			}
			got += len(out)
		}
		// Frame k needs input through k*1024 + 1600 - 1024.
		if want := (5000 - (lookahead)) / 1024; got != want {
			t.Fatalf("round %d: %d frames before Flush, want %d", round, got, want)
		}
		got += len(enc.Flush())
		if want := (5000+1023)/1024 + 1; got != want {
			t.Fatalf("round %d: %d frames in total, want %d", round, got, want)
		}
	}
	if _, err := enc.Encode(make([]int16, 3)); err == nil {
		t.Fatal("odd sample count accepted for stereo")
	}
	for _, bad := range [][3]int{{8000, 1, 32000}, {48000, 3, 128000}, {48000, 2, 1000}, {24000, 1, 400000}} {
		if _, err := NewEncoder(bad[0], bad[1], bad[2]); err == nil {
			t.Fatalf("NewEncoder%v accepted", bad)
		}
	}
}

func benchmarkEncode(b *testing.B, rate, channels, bitrate int) {
	s := musicLikeSignal(rate, channels)
	pcm := s.pcm()
	enc, err := NewEncoder(rate, channels, bitrate)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	frames := 0
	for frames < b.N {
		for i := 0; i+1024*channels <= len(pcm) && frames < b.N; i += 1024 * channels {
			out, _ := enc.Encode(pcm[i : i+1024*channels])
			frames += len(out)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Microseconds())/float64(b.N), "µs/frame")
}

func musicLikeSignal(rate, channels int) signal {
	return mixSignal(rate, channels, 6)
}

func BenchmarkEncode48kStereo256k(b *testing.B) { benchmarkEncode(b, 48000, 2, 256000) }
func BenchmarkEncode48kStereo128k(b *testing.B) { benchmarkEncode(b, 48000, 2, 128000) }
func BenchmarkEncode24kStereo64k(b *testing.B)  { benchmarkEncode(b, 24000, 2, 64000) }
func BenchmarkEncode24kMono32k(b *testing.B)    { benchmarkEncode(b, 24000, 1, 32000) }
