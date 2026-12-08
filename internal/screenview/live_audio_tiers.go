package screenview

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sync/atomic"
	"time"
)

// Adaptive audio: like the screen, the Work PC's sound picks its quality from
// the connection — lossless FLAC when bandwidth allows, then AAC-LC from
// 256 kbit/s down to 96 kbit/s at 48 kHz stereo, then AAC at 32 kHz
// (64 kbit/s) and 24 kHz mono (32 kbit/s) — stepping down quickly when audio
// is dropped or the screen's measured bandwidth falls, and back up slowly.
//
// Clients that list the formats they decode in the request's audio_codecs get
// tagged audio records (0x17); older clients keep the fixed AAC stream in
// 0x14 records. A change of tier starts a new stream: for a while the Work PC
// sends both the old and the new stream, and the client lines them up by
// their sound and crossfades, so the switch cannot be heard.

// Audio codecs a client can list in the request's audio_codecs.
const (
	AudioCodecFLAC = "flac"
	AudioCodecAAC  = "aac"
)

// recAudioTagged carries one tagged audio record:
// tag (1) | stream (2, big-endian) | stamp (8, big-endian) | data.
// The stamp is the moment of the Work PC's sound, in 48 kHz frames since the
// session's audio started, of the first sample the data decodes to (see
// live_audio_stamp.go); records of every stream share this clock.
const recAudioTagged byte = 0x17

// AudioRecordHeader is the size of a tagged audio record's header.
const AudioRecordHeader = 11

// Audio record tags.
const (
	// AudioTagAAC: ADTS AAC-LC frames (rate and channels in each header).
	AudioTagAAC byte = 1
	// AudioTagFLACConfig: "fLaC" and a STREAMINFO block; the stream's FLAC
	// frames follow.
	AudioTagFLACConfig byte = 3
	// AudioTagFLAC: one FLAC frame.
	AudioTagFLAC byte = 4
)

// AudioTier is one step of the audio quality ladder.
type AudioTier struct {
	Name     string // shown to people, such as "lossless" or "AAC 128k"
	Codec    string
	Rate     int
	Channels int
	// Bitrate is the tier's rate in bits per second; for FLAC an estimate
	// that the measured rate replaces.
	Bitrate int
}

// AudioTiers is the ladder, best first.
var AudioTiers = []AudioTier{
	{Name: "lossless", Codec: AudioCodecFLAC, Rate: 48000, Channels: 2, Bitrate: 1_000_000},
	{Name: "AAC 256k", Codec: AudioCodecAAC, Rate: 48000, Channels: 2, Bitrate: 256_000},
	{Name: "AAC 192k", Codec: AudioCodecAAC, Rate: 48000, Channels: 2, Bitrate: 192_000},
	{Name: "AAC 160k", Codec: AudioCodecAAC, Rate: 48000, Channels: 2, Bitrate: 160_000},
	{Name: "AAC 128k", Codec: AudioCodecAAC, Rate: 48000, Channels: 2, Bitrate: 128_000},
	{Name: "AAC 96k", Codec: AudioCodecAAC, Rate: 48000, Channels: 2, Bitrate: 96_000},
	{Name: "AAC 64k", Codec: AudioCodecAAC, Rate: 32000, Channels: 2, Bitrate: 64_000},
	{Name: "AAC 32k mono", Codec: AudioCodecAAC, Rate: 24000, Channels: 1, Bitrate: 32_000},
}

// AudioQualityAdaptive is the audio_quality that follows the connection.
const AudioQualityAdaptive = "adaptive"

// setAudioQuality pins the audio to a tier the client decodes, or lets it
// adapt again.
func (s *liveServer) setAudioQuality(tier string) error {
	if tier == "" || tier == AudioQualityAdaptive {
		s.audioPin.Store("")
		return nil
	}
	for _, candidate := range tiersFor(s.request.AudioCodecs) {
		if candidate.Name == tier {
			s.audioPin.Store(tier)
			return nil
		}
	}
	return commandError("bad_request", "unknown audio quality %q for this viewer", tier)
}

func (s *liveServer) pinnedAudioTier() string {
	tier, _ := s.audioPin.Load().(string)
	return tier
}

// AudioTierEncoder encodes the Work PC's 48 kHz stereo PCM for one tier.
// Records it returns hold a tag byte and data; the session adds the stream
// and stamp. An encoder whose output is delayed implements AudioDelayer.
type AudioTierEncoder interface {
	// Start returns records a client needs before any others (a FLAC
	// config), or nil.
	Start() [][]byte
	Encode(pcm []byte) ([][]byte, error)
	Close()
}

// AudioTierEncoderFactory opens an encoder for a tier.
type AudioTierEncoderFactory func(tier AudioTier) (AudioTierEncoder, error)

// PCMAudioSource streams a PC's sound as 48 kHz stereo 16-bit PCM.
type PCMAudioSource interface {
	RunPCM(ctx context.Context, deliver func(pcm []byte)) error
}

// tiersFor returns the tiers a client can decode, best first.
func tiersFor(codecs []string) []AudioTier {
	var out []AudioTier
	for _, tier := range AudioTiers {
		for _, codec := range codecs {
			if codec == tier.Codec {
				out = append(out, tier)
				break
			}
		}
	}
	return out
}

// audioLadder chooses the tier from bandwidth and lost audio.
type audioLadder struct {
	tiers   []AudioTier
	current int
	// stableSince is when audio last had to step down or lost records.
	stableSince time.Time
	// measured is the current tier's measured rate in bits per second.
	measured float64
}

const (
	// audioShare is the part of the measured bandwidth audio may use.
	audioShare = 0.25
	// audioUpAfter is how long audio must flow cleanly before stepping up.
	audioUpAfter = 10 * time.Second
	// audioUpHeadroom is how much more than a tier needs before using it.
	audioUpHeadroom = 1.5
	// audioOverlap is how long both streams are sent when switching.
	audioOverlap = 500 * time.Millisecond
)

func newAudioLadder(tiers []AudioTier) *audioLadder {
	ladder := &audioLadder{tiers: tiers, stableSince: time.Now()}
	// Start at AAC 128k, or the nearest tier the client decodes.
	ladder.current = len(tiers) - 1
	for i, tier := range tiers {
		if tier.Bitrate <= 128_000 {
			ladder.current = i
			break
		}
	}
	return ladder
}

func (l *audioLadder) rate(i int) float64 {
	rate := float64(l.tiers[i].Bitrate)
	if i == l.current && l.measured > rate {
		rate = l.measured
	}
	return rate
}

// decide returns the tier to use given the measured bandwidth (bits per
// second, 0 when unknown) and whether audio records were dropped since the
// last decision.
func (l *audioLadder) decide(now time.Time, bandwidth float64, dropped bool) int {
	budget := bandwidth * audioShare
	switch {
	case dropped || (bandwidth > 0 && l.rate(l.current) > budget):
		if l.current < len(l.tiers)-1 {
			l.current++
			l.measured = 0
		}
		l.stableSince = now
	case bandwidth > 0 && l.current > 0 && now.Sub(l.stableSince) >= audioUpAfter &&
		float64(l.tiers[l.current-1].Bitrate)*audioUpHeadroom <= budget:
		l.current--
		l.measured = 0
		l.stableSince = now
	}
	return l.current
}

// audioStream is one encoder's output, numbered for the client.
type audioStream struct {
	id      uint16
	tier    AudioTier
	encoder AudioTierEncoder
	stamper *audioStamper
	// until is when an old stream stops, once a newer one took over.
	until time.Time
}

func taggedRecord(stream uint16, stamp int64, record []byte) []byte {
	out := make([]byte, 0, AudioRecordHeader-1+len(record))
	out = append(out, record[0])
	out = binary.BigEndian.AppendUint16(out, stream)
	out = binary.BigEndian.AppendUint64(out, uint64(stamp))
	return append(out, record[1:]...)
}

// runAdaptiveAudio streams the Work PC's sound in tagged records, switching
// tiers as the connection allows.
func (s *liveServer) runAdaptiveAudio(ctx context.Context, source PCMAudioSource) error {
	ladder := newAudioLadder(tiersFor(s.request.AudioCodecs))
	if len(ladder.tiers) == 0 {
		return errors.New("the viewer decodes none of this Work PC's audio formats")
	}
	var streams []*audioStream
	var nextID uint16
	var dropped atomic.Bool
	send := func(stream *audioStream, records [][]byte) int {
		bytes := 0
		for _, record := range records {
			if len(record) < 2 {
				continue
			}
			bytes += len(record)
			if !s.outbox.sendUrgent(recAudioTagged, taggedRecord(stream.id, stream.stamper.stamp(record), record)) {
				dropped.Store(true)
			}
		}
		return bytes
	}
	var position int64
	// history is the last audioPreRoll frames of sound, given to a new
	// stream first so its codec has warmed up by the switch point.
	var history []byte
	// open starts a stream for tier index; the current one, if any, keeps
	// going for audioOverlap so the client can crossfade.
	open := func(index int) bool {
		tier := ladder.tiers[index]
		encoder, err := s.opts.AudioEncoders(tier)
		if err != nil {
			s.logf("screen audio: %s unavailable: %v", tier.Name, err)
			return false
		}
		nextID++
		first := position - int64(len(history)/4)
		stream := &audioStream{id: nextID, tier: tier, encoder: encoder, stamper: newAudioStamper(tier, encoder, first)}
		for _, old := range streams {
			if old.until.IsZero() {
				old.until = time.Now().Add(audioOverlap)
			}
		}
		streams = append(streams, stream)
		send(stream, encoder.Start())
		if len(history) > 0 {
			records, err := encoder.Encode(history)
			if err != nil {
				s.logf("screen audio: encode %s: %v", tier.Name, err)
			}
			send(stream, records)
		}
		s.audioTier.Store(tier.Name)
		s.pushStatusSoon()
		s.logf("screen audio: %s", tier.Name)
		return true
	}
	defer func() {
		for _, stream := range streams {
			stream.encoder.Close()
		}
	}()
	pcmQueue := make(chan []byte, 64)
	go func() {
		_ = source.RunPCM(ctx, func(pcm []byte) {
			select {
			case pcmQueue <- append([]byte(nil), pcm...):
			default: // the encoder fell behind; a gap beats growing delay
			}
		})
		close(pcmQueue)
	}()
	// Open the starting tier, or the next one down that is available.
	for index := ladder.current; index < len(ladder.tiers); index++ {
		if open(index) {
			ladder.current = index
			break
		}
	}
	var sentBytes int64
	windowStart := time.Now()
	decideTicker := time.NewTicker(time.Second)
	defer decideTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case pcm, ok := <-pcmQueue:
			if !ok {
				return nil
			}
			// A tier the viewer chose takes effect at once.
			if pinned := s.pinnedAudioTier(); pinned != "" && ladder.tiers[ladder.current].Name != pinned {
				for index, tier := range ladder.tiers {
					if tier.Name == pinned && open(index) {
						ladder.current = index
						ladder.stableSince = time.Now()
					}
				}
			}
			now := time.Now()
			live := streams[:0]
			for _, stream := range streams {
				if !stream.until.IsZero() && now.After(stream.until) {
					stream.encoder.Close()
					continue
				}
				live = append(live, stream)
				records, err := stream.encoder.Encode(pcm)
				if err != nil {
					s.logf("screen audio: encode %s: %v", stream.tier.Name, err)
					continue
				}
				bytes := send(stream, records)
				if stream.until.IsZero() {
					sentBytes += int64(bytes)
				}
			}
			streams = live
			position += int64(len(pcm) / 4)
			history = append(history, pcm...)
			if extra := len(history) - audioPreRoll*4; extra > 0 {
				history = append(history[:0], history[extra:]...)
			}
		case now := <-decideTicker.C:
			if elapsed := now.Sub(windowStart).Seconds(); elapsed > 0 && sentBytes > 0 {
				ladder.measured = float64(sentBytes) * 8 / elapsed
			}
			sentBytes, windowStart = 0, now
			if s.pinnedAudioTier() != "" {
				dropped.Store(false)
				continue
			}
			previous := ladder.current
			next := ladder.decide(now, s.bandwidthBits(), dropped.Swap(false))
			if next != previous && !open(next) {
				ladder.current = previous
			}
		}
	}
}

func (s *liveServer) currentAudioTier() string {
	tier, _ := s.audioTier.Load().(string)
	return tier
}

// bandwidthBits is the measured delivery rate in bits per second, or 0.
func (s *liveServer) bandwidthBits() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bandwidth * 8
}

// ParseAudioRecord splits a tagged audio record.
func ParseAudioRecord(record []byte) (tag byte, stream uint16, position int64, data []byte, err error) {
	if len(record) < AudioRecordHeader {
		return 0, 0, 0, nil, errors.New("short audio record")
	}
	return record[0], binary.BigEndian.Uint16(record[1:]), int64(binary.BigEndian.Uint64(record[3:])), record[AudioRecordHeader:], nil
}

// ResamplePCM converts 16-bit interleaved PCM between rates and channel
// counts: stereo to mono by averaging, mono to stereo by copying, and the
// rate by linear interpolation (averaging when the rate falls).
func ResamplePCM(pcm []byte, fromRate, fromChannels, toRate, toChannels int) []byte {
	frames := len(pcm) / (2 * fromChannels)
	if frames == 0 {
		return nil
	}
	if fromRate == toRate && fromChannels == toChannels {
		return pcm
	}
	sample := func(frame, channel int) float64 {
		if channel >= fromChannels {
			channel = fromChannels - 1
		}
		return float64(int16(binary.LittleEndian.Uint16(pcm[2*(frame*fromChannels+channel):])))
	}
	get := func(frame, channel int) float64 {
		if fromChannels == 2 && toChannels == 1 {
			return (sample(frame, 0) + sample(frame, 1)) / 2
		}
		return sample(frame, channel)
	}
	outFrames := frames * toRate / fromRate
	out := make([]byte, outFrames*toChannels*2)
	for i := range outFrames {
		position := float64(i) * float64(fromRate) / float64(toRate)
		base := int(position)
		fraction := position - float64(base)
		next := min(base+1, frames-1)
		for c := range toChannels {
			var value float64
			if fromRate > toRate {
				step := int(math.Ceil(float64(fromRate) / float64(toRate)))
				for k := range step {
					value += get(min(base+k, frames-1), c)
				}
				value /= float64(step)
			} else {
				value = get(base, c)*(1-fraction) + get(next, c)*fraction
			}
			binary.LittleEndian.PutUint16(out[2*(i*toChannels+c):], uint16(int16(max(-32768, min(32767, math.Round(value))))))
		}
	}
	return out
}

// AudioOutputRate and AudioOutputChannels are what AudioReceiver delivers.
const (
	AudioOutputRate     = 48000
	AudioOutputChannels = 2
)

// AudioStreamDecoder decodes one stream's records to PCM.
type AudioStreamDecoder interface {
	// Decode returns 16-bit PCM and its rate and channels.
	Decode(tag byte, data []byte) (pcm []byte, rate, channels int, err error)
	Close()
}

// AudioDecoderFactory opens a decoder for a stream from its first record.
type AudioDecoderFactory func(tag byte, data []byte) (AudioStreamDecoder, error)

// Streams reach the viewer with different delays (a codec's own plus the
// frames encoders and decoders wait for), up to about 80 ms apart. Every
// record's stamp says which moment of the Work PC's sound it decodes to, so
// the receiver switches at an exact moment: it keeps enough decoded sound
// back to crossfade even into a stream that is behind, and crossfades at the
// stamp of the first sound it held back once the new stream has decoded it.
const (
	// receiverHold is how much decoded audio the receiver keeps back, so a
	// crossfade has the old stream's next samples even when the new stream
	// is behind by the most measured (lossless after AAC 32k mono, about
	// 60 ms) plus the crossfade.
	receiverHold = 4320 // 90 ms
	// receiverFade is the crossfade length.
	receiverFade = 960 // 20 ms
	// receiverWarmup is how far into a new stream its codec may still be
	// warming up (its priming frame at the lowest rate); the Work PC starts
	// new streams 100 ms early, so this passes before the switch point.
	receiverWarmup = 2048
	// receiverResync: a stamp this far past where a stream's decoded sound
	// ends means records were lost; the receiver fills the gap with silence
	// so the stream's sound stays at its stamps. Smaller differences are
	// decoders that output a frame late, and are ignored.
	receiverResync = 4096
	// receiverStalled is how much of the new stream may arrive after the old
	// one stopped before the receiver switches without waiting for the
	// exact moment.
	receiverStalled = 9600 // 200 ms
)

type receivedStream struct {
	id      uint16
	decoder AudioStreamDecoder
	pcm     []int16 // 48 kHz stereo, not yet played
	// start is the stamp of pcm's first frame and first the stamp of the
	// stream's first record; started is false until the first record.
	start, first int64
	started      bool
}

func (s *receivedStream) end() int64 { return s.start + int64(len(s.pcm)/2) }

// AudioReceiver turns tagged audio records into a continuous 48 kHz stereo
// stream: it decodes each stream and, when the Work PC switches tiers,
// crossfades from the old stream into the new one at the same moment of the
// Work PC's sound, by the records' stamps, so the switch cannot be heard.
type AudioReceiver struct {
	newDecoder AudioDecoderFactory
	output     func(pcm []byte)
	current    *receivedStream
	next       *receivedStream
	// freshWhenOldGrew is how much of the new stream had arrived when the
	// old one last delivered sound.
	freshWhenOldGrew int
}

// NewAudioReceiver returns a receiver that plays through output.
func NewAudioReceiver(newDecoder AudioDecoderFactory, output func(pcm []byte)) *AudioReceiver {
	return &AudioReceiver{newDecoder: newDecoder, output: output}
}

// Close releases the decoders.
func (r *AudioReceiver) Close() {
	for _, stream := range []*receivedStream{r.current, r.next} {
		if stream != nil {
			stream.decoder.Close()
		}
	}
	r.current, r.next = nil, nil
}

// Add takes one tagged audio record.
func (r *AudioReceiver) Add(record []byte) error {
	tag, id, stamp, data, err := ParseAudioRecord(record)
	if err != nil {
		return err
	}
	var stream *receivedStream
	switch {
	case r.current != nil && id == r.current.id:
		stream = r.current
	case r.next != nil && id == r.next.id:
		stream = r.next
	case r.current != nil && streamBefore(id, r.current.id):
		return nil // an old stream's last records
	default:
		decoder, err := r.newDecoder(tag, data)
		if err != nil {
			return err
		}
		stream = &receivedStream{id: id, decoder: decoder}
		if r.current == nil {
			r.current = stream
		} else {
			if r.next != nil {
				r.next.decoder.Close()
			}
			r.next = stream
			r.freshWhenOldGrew = 0
		}
	}
	if !stream.started {
		stream.started, stream.start, stream.first = true, stamp, stamp
	}
	pcm, rate, channels, err := stream.decoder.Decode(tag, data)
	if err != nil {
		return err
	}
	if len(pcm) > 0 {
		pcm = ResamplePCM(pcm, rate, channels, AudioOutputRate, AudioOutputChannels)
		if gap := stamp - stream.end(); gap > receiverResync {
			stream.pcm = append(stream.pcm, make([]int16, 2*min(gap, AudioOutputRate))...)
			if gap > AudioOutputRate {
				// Far ahead: start over at the stamp.
				stream.pcm, stream.start = stream.pcm[:0], stamp
			}
		}
		stream.pcm = append(stream.pcm, bytesToSamples(pcm)...)
		if stream == r.current && r.next != nil {
			r.freshWhenOldGrew = len(r.next.pcm) / 2
		}
	}
	if r.next != nil {
		r.trySwitch()
	}
	r.flush()
	return nil
}

// streamBefore reports whether stream a precedes b (ids wrap around).
func streamBefore(a, b uint16) bool { return int16(a-b) < 0 }

// flush plays the current stream, always keeping receiverHold frames back,
// so a switch to a newer stream can crossfade from them.
func (r *AudioReceiver) flush() {
	if r.current == nil {
		return
	}
	hold := receiverHold * 2
	if len(r.current.pcm) <= hold {
		return
	}
	out := r.current.pcm[:len(r.current.pcm)-hold]
	r.output(samplesToBytes(out))
	r.current.start += int64(len(out) / 2)
	r.current.pcm = append(r.current.pcm[:0], r.current.pcm[len(r.current.pcm)-hold:]...)
}

// trySwitch crossfades into the new stream at the stamp of the first sound
// held back, once the new stream has decoded that moment (past its codec's
// warm-up) and the crossfade after it.
func (r *AudioReceiver) trySwitch() {
	old, fresh := r.current, r.next
	at := old.start
	fade := int64(min(receiverFade, len(old.pcm)/2))
	ready := max(fresh.first+receiverWarmup, fresh.start)
	stalled := len(fresh.pcm)/2-r.freshWhenOldGrew >= receiverStalled
	switch {
	case at >= ready && at+fade <= fresh.end():
	case stalled && ready+fade <= fresh.end():
		// The old stream stopped before the new one reached the moment:
		// continue the new one from where it is ready.
		at = max(at, ready)
		if at+fade > fresh.end() {
			at = fresh.end() - fade
		}
	default:
		return
	}
	if audioSwitchDebug != nil {
		audioSwitchDebug(fmt.Sprintf("switch: at %d; old held %d..%d; fresh %d..%d (first %d); stalled %t", at, old.start, old.end(), fresh.start, fresh.end(), fresh.first, stalled))
	}
	offset := int(at - fresh.start)
	mixed := make([]int16, 0, 2*fade)
	for i := range int(fade) {
		weight := 0.5 - 0.5*math.Cos(math.Pi*float64(i)/float64(fade))
		for c := range 2 {
			a := 0.0
			if 2*i+c < len(old.pcm) {
				a = float64(old.pcm[2*i+c])
			}
			b := float64(fresh.pcm[2*(offset+i)+c])
			mixed = append(mixed, int16(max(-32768, min(32767, a*(1-weight)+b*weight))))
		}
	}
	r.output(samplesToBytes(mixed))
	fresh.pcm = append([]int16(nil), fresh.pcm[2*(offset+int(fade)):]...)
	fresh.start = at + fade
	old.decoder.Close()
	r.current, r.next = fresh, nil
}

// audioSwitchDebug, when set by a test, hears how each switch lined up.
var audioSwitchDebug func(string)

func monoMix(samples []int16) []float64 {
	out := make([]float64, len(samples)/2)
	for i := range out {
		out[i] = (float64(samples[2*i]) + float64(samples[2*i+1])) / 2
	}
	return out
}

func bytesToSamples(pcm []byte) []int16 {
	out := make([]int16, len(pcm)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(pcm[2*i:]))
	}
	return out
}

func samplesToBytes(samples []int16) []byte {
	out := make([]byte, 2*len(samples))
	for i, v := range samples {
		binary.LittleEndian.PutUint16(out[2*i:], uint16(v))
	}
	return out
}

// errAudioFormat reports a record a decoder cannot take.
func errAudioFormat(tag byte) error { return fmt.Errorf("unexpected audio record tag %d", tag) }
