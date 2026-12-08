package screenview

import (
	"encoding/binary"
	"math"
	"testing"
	"time"
)

// fakeTierCodec stands in for a real tier encoder: it passes PCM through at
// its own rate and channels, delayed by delay frames at that rate and in
// blocks of block frames, as codecs' delays and frame sizes differ.
type fakeTierCodec struct {
	rate, channels, delay, block int
	pending                      []byte
	started                      bool
}

func (c *fakeTierCodec) Start() [][]byte { return nil }
func (c *fakeTierCodec) Close()          {}
func (c *fakeTierCodec) Delay48() int    { return c.delay * 48000 / c.rate }
func (c *fakeTierCodec) RecordFrames48(record []byte) int {
	return (len(record) - 1) / (2 * c.channels) * 48000 / c.rate
}

func (c *fakeTierCodec) Encode(pcm48 []byte) ([][]byte, error) {
	if !c.started {
		c.started = true
		c.pending = make([]byte, c.delay*2*c.channels)
	}
	c.pending = append(c.pending, ResamplePCM(pcm48, 48000, 2, c.rate, c.channels)...)
	var records [][]byte
	size := c.block * 2 * c.channels
	for len(c.pending) >= size {
		records = append(records, append([]byte{AudioTagAAC}, c.pending[:size]...))
		c.pending = c.pending[size:]
	}
	return records, nil
}

type fakeStreamDecoder struct{ rate, channels int }

func (d fakeStreamDecoder) Decode(tag byte, data []byte) ([]byte, int, int, error) {
	return data, d.rate, d.channels, nil
}
func (fakeStreamDecoder) Close() {}

// TestAudioReceiverSwitchesAtTheStamps streams the sweep through tier
// switches with stand-in codecs of different delays and frame sizes — to
// 24 kHz mono and back, ahead and behind — and checks that after every
// switch the played sound continues exactly where it was.
func TestAudioReceiverSwitchesAtTheStamps(t *testing.T) {
	type tierCodec struct {
		rate, channels, delay, block int
	}
	codecs := []tierCodec{{48000, 2, 0, 960}, {48000, 2, 1024, 1024}, {24000, 1, 1024, 1024}, {48000, 2, 0, 1024}, {32000, 2, 1024, 1024}, {24000, 1, 1024, 1024}, {48000, 2, 0, 960}}
	var played []int16
	audioSwitchDebug = func(text string) { t.Log(text) }
	defer func() { audioSwitchDebug = nil }()
	formats := map[uint16]tierCodec{}
	var current uint16
	receiver := NewAudioReceiver(func(tag byte, data []byte) (AudioStreamDecoder, error) {
		f := formats[current]
		return fakeStreamDecoder{rate: f.rate, channels: f.channels}, nil
	}, func(pcm []byte) { played = append(played, bytesToSamples(pcm)...) })
	sender := newTestAudioSender(receiver.Add, int(audioOverlap/time.Millisecond*48))
	sender.before = func(id uint16, _ int64) { current = id }
	const chunk, every = 480, 48000
	total := every * (len(codecs) + 1)
	next := 0
	for frame := 0; frame < total; frame += chunk {
		if frame%every == 0 && next < len(codecs) {
			f := codecs[next]
			formats[sender.nextID+1] = f
			if _, err := sender.open(AudioTier{Rate: f.rate, Channels: f.channels}, &fakeTierCodec{rate: f.rate, channels: f.channels, delay: f.delay, block: f.block}); err != nil {
				t.Fatal(err)
			}
			next++
		}
		if err := sender.push(sweepPCM(frame, chunk)); err != nil {
			t.Fatal(err)
		}
	}
	sender.close()
	if frames := len(played) / 2; frames < total-12000 {
		t.Fatalf("played %d frames of %d: audio was lost", frames, total)
	}
	worst, at := sweepMoves(t, played, 12000)
	t.Logf("played %d frames; largest move %.2f frames at %.2f s", len(played)/2, worst, float64(at)/48000)
	if worst > 2 {
		t.Fatalf("a switch repeated or skipped sound: it moved %.2f frames", worst)
	}
}

// TestAudioReceiverSwitchesInSilenceAndSteadyTones switches between exact
// stand-in codecs of different delays while the sound is a steady 1 kHz tone
// that stops and starts at irregular moments, so switches land in silence
// and mid-tone, where matching by sound cannot tell one cycle from the next.
// The first stream has no delay, so played frame i must be source frame i.
func TestAudioReceiverSwitchesInSilenceAndSteadyTones(t *testing.T) {
	signal := func(frame int) int16 {
		if (frame/7919)%3 == 0 {
			return 0
		}
		return int16(math.Round(8000 * math.Sin(2*math.Pi*1000*float64(frame)/48000)))
	}
	type tierCodec struct{ delay, block int }
	codecs := []tierCodec{{0, 960}, {1024, 1024}, {0, 1024}, {2048, 1024}, {0, 960}, {3000, 512}, {0, 1024}}
	var played []int16
	switches := 0
	audioSwitchDebug = func(string) { switches++ }
	defer func() { audioSwitchDebug = nil }()
	receiver := NewAudioReceiver(func(tag byte, data []byte) (AudioStreamDecoder, error) {
		return fakeStreamDecoder{rate: 48000, channels: 2}, nil
	}, func(pcm []byte) { played = append(played, bytesToSamples(pcm)...) })
	sender := newTestAudioSender(receiver.Add, int(audioOverlap/time.Millisecond*48))
	const chunk, every = 480, 20160
	total := every * (len(codecs) + 1)
	next := 0
	for frame := 0; frame < total; frame += chunk {
		if frame%every == 0 && next < len(codecs) {
			f := codecs[next]
			if _, err := sender.open(AudioTier{Rate: 48000, Channels: 2}, &fakeTierCodec{rate: 48000, channels: 2, delay: f.delay, block: f.block}); err != nil {
				t.Fatal(err)
			}
			next++
		}
		pcm := make([]byte, chunk*4)
		for i := range chunk {
			v := uint16(signal(frame + i))
			binary.LittleEndian.PutUint16(pcm[4*i:], v)
			binary.LittleEndian.PutUint16(pcm[4*i+2:], v)
		}
		if err := sender.push(pcm); err != nil {
			t.Fatal(err)
		}
	}
	sender.close()
	if switches != len(codecs)-1 {
		t.Fatalf("%d switches for %d tier changes", switches, len(codecs)-1)
	}
	frames := len(played) / 2
	if frames < total-12000 {
		t.Fatalf("played %d frames of %d", frames, total)
	}
	for i := range frames {
		if d := int(played[2*i]) - int(signal(i)); d > 1 || d < -1 {
			t.Fatalf("frame %d (%.3f s) is %d, source %d: the sound moved", i, float64(i)/48000, played[2*i], signal(i))
		}
	}
	t.Logf("%d frames played exactly as sent across %d switches", frames, switches)
}

// TestAudioReceiverKeepsLostRecordsInPlace drops 200 ms of a stream's
// records, as a full send queue does, and checks the sound after the gap is
// still at its stamps: the receiver fills the gap with silence.
func TestAudioReceiverKeepsLostRecordsInPlace(t *testing.T) {
	var played []int16
	receiver := NewAudioReceiver(func(tag byte, data []byte) (AudioStreamDecoder, error) {
		return fakeStreamDecoder{rate: 48000, channels: 2}, nil
	}, func(pcm []byte) { played = append(played, bytesToSamples(pcm)...) })
	tier := AudioTier{Rate: 48000, Channels: 2}
	encoder := &fakeTierCodec{rate: 48000, channels: 2, block: 960}
	stamper := newAudioStamper(tier, encoder, 0)
	const total = 48000 * 2
	for frame := 0; frame < total; frame += 480 {
		records, _ := encoder.Encode(sweepPCM(frame, 480))
		for _, record := range records {
			stamp := stamper.stamp(record)
			if stamp >= 48000 && stamp < 48000+9600 {
				continue // lost
			}
			if err := receiver.Add(taggedRecord(1, stamp, record)); err != nil {
				t.Fatal(err)
			}
		}
	}
	want := bytesToSamples(sweepPCM(0, total))
	for i := 0; i < len(played)/2; i++ {
		lost := i >= 48000 && i < 48000+9600
		if (lost && played[2*i] != 0) || (!lost && played[2*i] != want[2*i]) {
			t.Fatalf("frame %d is %d, want %d (lost %t)", i, played[2*i], want[2*i], lost)
		}
	}
	if len(played)/2 < total-receiverHold {
		t.Fatalf("played %d frames", len(played)/2)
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
