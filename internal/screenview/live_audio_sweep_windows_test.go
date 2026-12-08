//go:build windows

package screenview

import (
	"encoding/binary"
	"math"
	"os"
	"testing"

	"deskferry/internal/mfcodec"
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

// TestTierSwitchesKeepTheSoundInPlace runs the sweep through the Work PC's
// real encoders, switching through every tier with a session's overlap, and
// decodes it as the Windows viewer does, including the largest jumps both
// ways. After every switch the played sound must continue exactly where it
// was: no part repeated or skipped.
func TestTierSwitchesKeepTheSoundInPlace(t *testing.T) {
	var tiers []AudioTier
	tiers = append(tiers, AudioTiers...)
	// Then the largest jumps, both ways.
	low := AudioTiers[len(AudioTiers)-1]
	tiers = append(tiers, AudioTiers[0], low, AudioTiers[0], AudioTiers[6], AudioTiers[1], low, AudioTiers[2], low, AudioTiers[0])
	var played []int16
	// DESKFERRY_AUDIO_DUMP records each record's decoded sound (stream id,
	// sample count, 48 kHz stereo samples, little-endian) so other viewers'
	// receivers can replay exactly what Windows' decoders produced.
	var dump []byte
	decoderFor := func(id uint16) AudioDecoderFactory {
		return func(tag byte, data []byte) (AudioStreamDecoder, error) {
			decoder, err := testViewerDecoder(tag, data)
			if err != nil || os.Getenv("DESKFERRY_AUDIO_DUMP") == "" {
				return decoder, err
			}
			return &dumpingDecoder{decoder, id, &dump}, nil
		}
	}
	var streamID uint16
	receiver := NewAudioReceiver(func(tag byte, data []byte) (AudioStreamDecoder, error) {
		return decoderFor(streamID)(tag, data)
	}, func(pcm []byte) { played = append(played, bytesToSamples(pcm)...) })
	defer receiver.Close()
	var switches []string
	audioSwitchDebug = func(s string) { switches = append(switches, s) }
	defer func() { audioSwitchDebug = nil }()
	type live struct {
		id      uint16
		encoder AudioTierEncoder
		until   int
	}
	var streams []*live
	const chunk, every = 480, 48000 * 3 / 2
	total := every * (len(tiers) + 1)
	overlap := 48 * int(audioOverlap.Milliseconds())
	next := 0
	var switchedAt []int
	for frame := 0; frame < total; frame += chunk {
		if frame%every == 0 && frame > 0 && next < len(tiers) || frame == 0 {
			encoder, err := WindowsAudioEncoders(tiers[next])
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range streams {
				if s.until < 0 {
					s.until = frame + overlap
				}
			}
			s := &live{id: uint16(next + 1), encoder: encoder, until: -1}
			streamID = s.id
			for _, record := range encoder.Start() {
				if err := receiver.Add(taggedRecord(s.id, int64(frame), record)); err != nil {
					t.Fatal(err)
				}
			}
			streams = append(streams, s)
			switchedAt = append(switchedAt, frame)
			next++
		}
		pcm := make([]byte, chunk*4)
		for i := range chunk {
			v := uint16(int16(math.Round(sweepAt(float64(frame + i)))))
			binary.LittleEndian.PutUint16(pcm[4*i:], v)
			binary.LittleEndian.PutUint16(pcm[4*i+2:], v)
		}
		kept := streams[:0]
		for _, s := range streams {
			if s.until >= 0 && frame >= s.until {
				s.encoder.Close()
				continue
			}
			kept = append(kept, s)
			records, err := s.encoder.Encode(pcm)
			if err != nil {
				t.Fatal(err)
			}
			streamID = s.id
			for _, record := range records {
				if err := receiver.Add(taggedRecord(s.id, int64(frame), record)); err != nil {
					t.Fatal(err)
				}
			}
		}
		streams = kept
	}
	for _, s := range streams {
		s.encoder.Close()
	}
	for _, s := range switches {
		t.Log(s)
	}
	if path := os.Getenv("DESKFERRY_AUDIO_DUMP"); path != "" {
		if err := os.WriteFile(path, dump, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mono := monoMix(played)
	const window, hop = 2400, 480
	// The first stream's delay, found by a wide search.
	position, _ := sweepPosition(mono, 12000, window, 0, 3000)
	worst := 0.0
	worstAt := 0
	for at := 12000; at+window <= len(mono); at += hop {
		next, snr := sweepPosition(mono, at, window, position, 8)
		if snr < 10 {
			// Lost: search wide to see how far the sound moved.
			next, snr = sweepPosition(mono, at, window, position, 6000)
		}
		if move := math.Abs(next - position); move > worst {
			worst, worstAt = move, at
		}
		if math.Abs(next-position) > 4 {
			t.Logf("at frame %d (%.2f s) the sound moved %+.2f frames (%.1f dB)", at, float64(at)/48000, next-position, snr)
		}
		position = next
	}
	t.Logf("played %d frames; largest move %.2f frames at %.2f s; tiers switched at %v", len(mono), worst, float64(worstAt)/48000, switchedAt)
	// Low tiers' coding noise moves the estimate by a frame or two; a
	// misaligned switch moves it by hundreds.
	if worst > 4 {
		t.Errorf("a switch repeated or skipped sound")
	}
}

// testViewerDecoder decodes as the Windows viewer does: FLAC with
// DeskFerry's decoder, AAC with Media Foundation.
func testViewerDecoder(tag byte, data []byte) (AudioStreamDecoder, error) {
	if tag == AudioTagFLACConfig {
		return NewFLACStreamDecoder(data)
	}
	rate, channels, err := ADTSFormat(data)
	if err != nil {
		return nil, err
	}
	decoder, err := mfcodec.NewAACDecoder(rate, channels)
	if err != nil {
		return nil, err
	}
	return &testAACDecoder{decoder, rate, channels}, nil
}

// dumpingDecoder records what a stream's decoder produced, resampled to
// 48 kHz stereo as every viewer plays it, with an empty entry for records
// that produced nothing.
type dumpingDecoder struct {
	AudioStreamDecoder
	id   uint16
	dump *[]byte
}

func (d *dumpingDecoder) Decode(tag byte, data []byte) ([]byte, int, int, error) {
	pcm, rate, channels, err := d.AudioStreamDecoder.Decode(tag, data)
	out := ResamplePCM(pcm, rate, channels, AudioOutputRate, AudioOutputChannels)
	*d.dump = binary.LittleEndian.AppendUint16(*d.dump, d.id)
	*d.dump = binary.LittleEndian.AppendUint32(*d.dump, uint32(len(out)/2))
	*d.dump = append(*d.dump, out...)
	return pcm, rate, channels, err
}
