//go:build windows

package screenview

import (
	"encoding/binary"
	"math"
	"testing"

	"deskferry/internal/mfcodec"
)

// TestRealTierSwitchesAreSeamless runs a chirp through the Work PC's real
// encoders — FLAC, then AAC 192k, AAC 96k and back to FLAC — switching with
// the same overlap as a session, and decodes it as the Windows viewer does.
// The played sound must have no gap and no audible jump.
func TestRealTierSwitchesAreSeamless(t *testing.T) {
	tiers := []AudioTier{AudioTiers[0], AudioTiers[1], AudioTiers[2], AudioTiers[6], AudioTiers[7], AudioTiers[5], AudioTiers[0]}
	var played []int16
	receiver := NewAudioReceiver(func(tag byte, data []byte) (AudioStreamDecoder, error) {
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
	}, func(pcm []byte) { played = append(played, bytesToSamples(pcm)...) })
	defer receiver.Close()
	type live struct {
		id      uint16
		encoder AudioTierEncoder
		until   int
	}
	var streams []*live
	const chunk, total, every = 480, 48000 * 14, 48000 * 2
	overlap := 48 * int(audioOverlap.Milliseconds())
	next := 0
	chirp := func(start, frames int) []byte {
		out := make([]byte, frames*4)
		for i := range frames {
			x := float64(start+i) / 48000
			value := int16(9000 * math.Sin(2*math.Pi*(300*x+40*x*x)))
			binary.LittleEndian.PutUint16(out[4*i:], uint16(value))
			binary.LittleEndian.PutUint16(out[4*i+2:], uint16(value))
		}
		return out
	}
	for frame := 0; frame < total; frame += chunk {
		if frame%every == 0 && next < len(tiers) {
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
			for _, record := range encoder.Start() {
				if err := receiver.Add(taggedRecord(s.id, int64(frame), record)); err != nil {
					t.Fatal(err)
				}
			}
			streams = append(streams, s)
			next++
		}
		pcm := chirp(frame, chunk)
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
	frames := len(played) / 2
	if frames < total-12000 {
		t.Fatalf("played %d frames of %d: audio was lost", frames, total)
	}
	natural := 2 * math.Pi * (300 + 80*float64(total)/48000) / 48000 * 9000
	worst := 0.0
	worstAt := 0
	for i := 6000; i < frames; i++ {
		if step := math.Abs(float64(played[2*i]) - float64(played[2*(i-1)])); step > worst {
			worst, worstAt = step, i
		}
	}
	t.Logf("largest step at frame %d (%.2f s; tiers switch every %d s)", worstAt, float64(worstAt)/48000, every/48000)
	t.Logf("played %d of %d frames; largest step %.0f (chirp's own %.0f)", frames, total, worst, natural)
	if worst > natural*2.5 {
		t.Fatalf("a switch was audible: a step of %.0f", worst)
	}
}

type testAACDecoder struct {
	decoder        *mfcodec.AACDecoder
	rate, channels int
}

func (d *testAACDecoder) Decode(tag byte, data []byte) ([]byte, int, int, error) {
	pcm, err := d.decoder.Decode(data)
	return pcm, d.rate, d.channels, err
}
func (d *testAACDecoder) Close() { d.decoder.Close() }
