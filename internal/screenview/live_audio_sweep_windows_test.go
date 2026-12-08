//go:build windows

package screenview

import (
	"encoding/binary"
	"math"
	"os"
	"testing"

	"deskferry/internal/mfcodec"
)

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
	// stamp, sample count, 48 kHz stereo samples, little-endian) so other
	// viewers' receivers can replay exactly what Windows' decoders produced.
	var dump []byte
	var stamp int64
	decoderFor := func(id uint16) AudioDecoderFactory {
		return func(tag byte, data []byte) (AudioStreamDecoder, error) {
			decoder, err := testViewerDecoder(tag, data)
			if err != nil || os.Getenv("DESKFERRY_AUDIO_DUMP") == "" {
				return decoder, err
			}
			return &dumpingDecoder{decoder, id, &stamp, &dump}, nil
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
	sender := newTestAudioSender(receiver.Add, 48*int(audioOverlap.Milliseconds()))
	sender.before = func(id uint16, recordStamp int64) { streamID, stamp = id, recordStamp }
	const chunk, every = 480, 48000 * 3 / 2
	total := every * (len(tiers) + 1)
	next := 0
	for frame := 0; frame < total; frame += chunk {
		if frame%every == 0 && next < len(tiers) {
			encoder, err := WindowsAudioEncoders(tiers[next])
			if err != nil {
				t.Fatal(err)
			}
			if _, err := sender.open(tiers[next], encoder); err != nil {
				t.Fatal(err)
			}
			next++
		}
		if err := sender.push(sweepPCM(frame, chunk)); err != nil {
			t.Fatal(err)
		}
	}
	sender.close()
	for _, s := range switches {
		t.Log(s)
	}
	if len(switches) != len(tiers)-1 {
		t.Errorf("%d switches for %d tier changes", len(switches), len(tiers)-1)
	}
	if path := os.Getenv("DESKFERRY_AUDIO_DUMP"); path != "" {
		if err := os.WriteFile(path, dump, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	worst, at := sweepMoves(t, played, 12000)
	t.Logf("played %d frames; largest move %.2f frames at %.2f s", len(played)/2, worst, float64(at)/48000)
	// Low tiers' coding noise moves the estimate by a frame or two; a
	// misaligned switch moves it by hundreds.
	if worst > 4 {
		t.Errorf("a switch repeated or skipped sound")
	}
}

// TestTierStampsMatchTheSound encodes the sweep at every tier from a frame
// partway into it, decodes it as the Windows viewer does, and checks that
// each record's stamp is the moment of the sweep its decoded sound starts
// at: the encoders' delays (none for FLAC and Media Foundation's AAC, the
// priming frame for DeskFerry's) are what the Work PC assumes.
func TestTierStampsMatchTheSound(t *testing.T) {
	const first = 123456
	for _, tier := range AudioTiers {
		encoder, err := WindowsAudioEncoders(tier)
		if err != nil {
			t.Fatal(err)
		}
		stamper := newAudioStamper(tier, encoder, first)
		var decoder AudioStreamDecoder
		var decoded []int16
		var start int64
		feed := func(records [][]byte) {
			for _, record := range records {
				stamp := stamper.stamp(record)
				if decoder == nil {
					if decoder, err = testViewerDecoder(record[0], record[1:]); err != nil {
						t.Fatal(err)
					}
					start = stamp
				}
				pcm, rate, channels, err := decoder.Decode(record[0], record[1:])
				if err != nil {
					t.Fatal(err)
				}
				decoded = append(decoded, bytesToSamples(ResamplePCM(pcm, rate, channels, 48000, 2))...)
			}
		}
		feed(encoder.Start())
		for frame := 0; frame < 48000*2; frame += 480 {
			records, err := encoder.Encode(sweepPCM(first+frame, 480))
			if err != nil {
				t.Fatal(err)
			}
			feed(records)
		}
		encoder.Close()
		decoder.Close()
		mono := monoMix(decoded)
		// Decoded frame i should be the sweep at start + i: measure where
		// three stretches sit and compare.
		worst := 0.0
		for _, at := range []int{12000, 36000, 60000} {
			position, _ := sweepPosition(mono, at, 2400, float64(start), 3000)
			worst = max(worst, math.Abs(position-float64(start)))
		}
		t.Logf("%-13s stamps are off by up to %.2f frames", tier.Name, worst)
		if worst > 2 {
			t.Errorf("%s: the stamps do not match the sound (off by %.2f frames)", tier.Name, worst)
		}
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
	id    uint16
	stamp *int64
	dump  *[]byte
}

func (d *dumpingDecoder) Decode(tag byte, data []byte) ([]byte, int, int, error) {
	pcm, rate, channels, err := d.AudioStreamDecoder.Decode(tag, data)
	out := ResamplePCM(pcm, rate, channels, AudioOutputRate, AudioOutputChannels)
	*d.dump = binary.LittleEndian.AppendUint16(*d.dump, d.id)
	*d.dump = binary.LittleEndian.AppendUint64(*d.dump, uint64(*d.stamp))
	*d.dump = binary.LittleEndian.AppendUint32(*d.dump, uint32(len(out)/2))
	*d.dump = append(*d.dump, out...)
	return pcm, rate, channels, err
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
