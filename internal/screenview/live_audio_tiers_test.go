package screenview

import (
	"encoding/binary"
	"math"
	"testing"
	"time"
)

// fakeAudioCodec stands in for a real codec: it passes PCM through at its own
// rate and channels, delayed by delay frames, as codecs' start-up delays
// differ between tiers.
type fakeAudioCodec struct {
	rate, channels, delay int
	pending               int
}

func (c *fakeAudioCodec) encode(pcm48 []byte) []byte {
	pcm := ResamplePCM(pcm48, 48000, 2, c.rate, c.channels)
	if c.pending < c.delay {
		lead := min(c.delay-c.pending, 1<<20)
		c.pending += lead
		pcm = append(make([]byte, lead*2*c.channels), pcm...)
	}
	return pcm
}

type fakeStreamDecoder struct{ rate, channels int }

func (d fakeStreamDecoder) Decode(tag byte, data []byte) ([]byte, int, int, error) {
	return data, d.rate, d.channels, nil
}
func (fakeStreamDecoder) Close() {}

// tone returns 48 kHz stereo PCM of a 440 Hz tone from frame start.
func tone(start, frames int) []byte {
	out := make([]byte, frames*4)
	for i := range frames {
		x := float64(start+i) / 48000
		value := int16(9000 * math.Sin(2*math.Pi*(300*x+40*x*x)))
		binary.LittleEndian.PutUint16(out[4*i:], uint16(value))
		binary.LittleEndian.PutUint16(out[4*i+2:], uint16(value))
	}
	return out
}

// TestAudioReceiverSwitchesWithoutAGap streams a tone through several tier
// switches — with different codec delays, and to 24 kHz mono and back — and
// checks the played sound has neither a gap nor a jump.
func TestAudioReceiverSwitchesWithoutAGap(t *testing.T) {
	type tierCodec struct {
		rate, channels, delay int
	}
	tiers := []tierCodec{{48000, 2, 1024}, {48000, 2, 2600}, {24000, 1, 700}, {48000, 2, 0}}
	var played []int16
	audioSwitchDebug = func(text string) { t.Log(text) }
	defer func() { audioSwitchDebug = nil }()
	formats := map[uint16]tierCodec{}
	receiver := NewAudioReceiver(func(tag byte, data []byte) (AudioStreamDecoder, error) {
		return nil, nil
	}, func(pcm []byte) { played = append(played, bytesToSamples(pcm)...) })
	receiver.newDecoder = func(tag byte, data []byte) (AudioStreamDecoder, error) { return nil, nil }
	var current uint16
	receiver.newDecoder = func(tag byte, data []byte) (AudioStreamDecoder, error) {
		f := formats[current]
		return fakeStreamDecoder{rate: f.rate, channels: f.channels}, nil
	}
	type live struct {
		id    uint16
		codec *fakeAudioCodec
		until int // frame when an old stream stops, or -1
	}
	var streams []*live
	const chunk = 480 // 10 ms
	const total = 48000 * 6
	switchEvery := 48000
	overlap := int(audioOverlap / time.Millisecond * 48)
	next := 0
	for frame := 0; frame < total; frame += chunk {
		if frame%switchEvery == 0 && next < len(tiers) {
			f := tiers[next]
			id := uint16(next + 1)
			formats[id] = f
			for _, s := range streams {
				if s.until < 0 {
					s.until = frame + overlap
				}
			}
			streams = append(streams, &live{id: id, codec: &fakeAudioCodec{rate: f.rate, channels: f.channels, delay: f.delay}, until: -1})
			next++
		}
		pcm := tone(frame, chunk)
		kept := streams[:0]
		for _, s := range streams {
			if s.until >= 0 && frame >= s.until {
				continue
			}
			kept = append(kept, s)
			current = s.id
			record := taggedRecord(s.id, int64(frame), append([]byte{AudioTagAAC}, s.codec.encode(pcm)...))
			if err := receiver.Add(record); err != nil {
				t.Fatal(err)
			}
		}
		streams = kept
	}
	frames := len(played) / 2
	// Codec delays make the start lag; after that every frame must follow
	// on: no gap (length) and no jump (step between neighbours).
	if frames < total-6000 {
		t.Fatalf("played %d frames of %d: audio was lost", frames, total)
	}
	maxStep := 2 * math.Pi * (300 + 80*6) / 48000 * 9000 // the chirp's largest natural step
	worst := 0.0
	start := 4000
	for i := start + 1; i < frames; i++ {
		step := math.Abs(float64(played[2*i]) - float64(played[2*(i-1)]))
		worst = max(worst, step)
		if step > maxStep*2.5 {
			t.Logf("jump %.0f at frame %d", step, i)
		}
	}
	t.Logf("played %d frames; largest step %.0f (tone's own %.0f)", frames, worst, maxStep)
	if worst > maxStep*2.5 {
		t.Fatalf("a switch was audible: a step of %.0f against the tone's %.0f", worst, maxStep)
	}
}

func TestAudioLadderStepsDownFastAndUpSlowly(t *testing.T) {
	ladder := newAudioLadder(tiersFor([]string{AudioCodecFLAC, AudioCodecAAC}))
	if ladder.tiers[ladder.current].Name != "AAC 128k" {
		t.Fatalf("starts at %s", ladder.tiers[ladder.current].Name)
	}
	now := time.Now()
	// 400 kbit/s: a quarter is 100k, below 128k: step down at once.
	if got := ladder.tiers[ladder.decide(now, 400_000, false)].Name; got != "AAC 96k" {
		t.Fatalf("after a squeeze: %s", got)
	}
	// Plenty of bandwidth: no step up before 10 s.
	now = now.Add(5 * time.Second)
	if got := ladder.tiers[ladder.decide(now, 20_000_000, false)].Name; got != "AAC 96k" {
		t.Fatalf("stepped up too soon: %s", got)
	}
	for range 20 {
		now = now.Add(11 * time.Second)
		ladder.decide(now, 20_000_000, false)
	}
	if got := ladder.tiers[ladder.current].Name; got != "lossless" {
		t.Fatalf("with plenty of bandwidth: %s", got)
	}
	if got := ladder.tiers[ladder.decide(now, 20_000_000, true)].Name; got != "AAC 256k" {
		t.Fatalf("after dropped audio: %s", got)
	}
	if got := tiersFor([]string{AudioCodecAAC}); got[0].Name != "AAC 256k" || len(got) != len(AudioTiers)-1 {
		t.Fatalf("AAC-only ladder %v", got)
	}
}
