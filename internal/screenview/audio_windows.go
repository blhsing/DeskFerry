//go:build windows

package screenview

import (
	"context"
	"fmt"
	"strings"
	"time"

	"deskferry/internal/aacenc"
	"deskferry/internal/mfcodec"
	"deskferry/internal/winaudio"
)

// The Work PC's sound: loopback capture of the default output, encoded as
// AAC-LC at 48 kHz stereo.
const (
	workAudioRate    = 48000
	workAudioBitrate = 128000
	// VirtualMicDevice is part of the name of VB-CABLE's playback side; what
	// is played into it comes out of the "CABLE Output" microphone.
	VirtualMicDevice = "CABLE Input"
)

type loopbackAudio struct{}

// WindowsAudioSource opens the Work PC's sound.
func WindowsAudioSource() (AudioSource, error) {
	if outputs, err := winaudio.Devices(false); err != nil || len(outputs) == 0 {
		return nil, winaudio.ErrNoDevice
	}
	return loopbackAudio{}, nil
}

// Run streams the fixed AAC 128k sound older viewers expect.
func (source loopbackAudio) Run(ctx context.Context, deliver func(adts []byte)) error {
	encoder, err := mfcodec.NewAACEncoder(workAudioRate, 2, workAudioBitrate)
	if err != nil {
		return err
	}
	defer encoder.Close()
	return source.RunPCM(ctx, func(pcm []byte) {
		if frames, err := encoder.Encode(pcm); err == nil && len(frames) > 0 {
			deliver(frames)
		}
	})
}

// RunPCM streams the Work PC's sound as 48 kHz stereo PCM. Loopback delivers
// nothing while nothing plays; viewers' jitter buffers refill when sound
// resumes.
func (loopbackAudio) RunPCM(ctx context.Context, deliver func(pcm []byte)) error {
	format := winaudio.Format{Rate: workAudioRate, Channels: 2}
	for ctx.Err() == nil {
		err := winaudio.NewLoopback(format).Run(ctx, deliver)
		if err == nil || ctx.Err() != nil {
			return nil
		}
		// The default output changed or went away: try again shortly.
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(2 * time.Second):
		}
	}
	return nil
}

// VirtualMicAvailable reports whether VB-CABLE is installed.
func VirtualMicAvailable() bool {
	outputs, err := winaudio.Devices(false)
	if err != nil {
		return false
	}
	for _, name := range outputs {
		if strings.Contains(strings.ToLower(name), strings.ToLower(VirtualMicDevice)) {
			return true
		}
	}
	return false
}

// VirtualMicSink plays the remote microphone into VB-CABLE.
func VirtualMicSink() (MicSink, error) {
	return winaudio.NewPlayer(winaudio.Format{Rate: MicRate, Channels: MicChannels},
		winaudio.PlayerOptions{Device: VirtualMicDevice, Target: 60 * time.Millisecond, Limit: 200 * time.Millisecond})
}

// WindowsAudioEncoders opens the Work PC's encoder for an audio tier: FLAC
// from internal/flac, AAC at 96–192 kbit/s and 48 kHz from Media
// Foundation, and other AAC tiers from DeskFerry's own encoder.
func WindowsAudioEncoders(tier AudioTier) (AudioTierEncoder, error) {
	switch tier.Codec {
	case AudioCodecFLAC:
		return newFLACTierEncoder(tier)
	case AudioCodecAAC:
		if tier.Rate == 48000 && tier.Channels == 2 && tier.Bitrate >= 96_000 && tier.Bitrate <= 192_000 && tier.Bitrate%32_000 == 0 {
			encoder, err := mfcodec.NewAACEncoder(tier.Rate, tier.Channels, tier.Bitrate)
			if err != nil {
				return nil, err
			}
			return &aacTierEncoder{tier: tier, encode: encoder.Encode, close: encoder.Close}, nil
		}
		return newOwnAACTierEncoder(tier)
	}
	return nil, errAudioFormat(0)
}

// aacTierEncoder wraps an AAC encoder that takes PCM at the tier's rate and
// channels and returns ADTS frames.
type aacTierEncoder struct {
	tier   AudioTier
	encode func(pcm []byte) ([]byte, error)
	close  func()
	// delay48 is how many 48 kHz frames a decoder outputs before the first
	// input frame: DeskFerry's encoder's priming frame; Media Foundation's
	// encoder leaves none (TestTierStampsMatchTheSound checks both).
	delay48 int
}

func (e *aacTierEncoder) Delay48() int { return e.delay48 }

func (e *aacTierEncoder) Start() [][]byte { return nil }

func (e *aacTierEncoder) Encode(pcm []byte) ([][]byte, error) {
	pcm = ResamplePCM(pcm, 48000, 2, e.tier.Rate, e.tier.Channels)
	frames, err := e.encode(pcm)
	if err != nil || len(frames) == 0 {
		return nil, err
	}
	return [][]byte{append([]byte{AudioTagAAC}, frames...)}, nil
}

func (e *aacTierEncoder) Close() { e.close() }

// newOwnAACTierEncoder opens DeskFerry's own AAC encoder, for the tiers
// Media Foundation cannot encode (256 kbit/s and the low tiers).
func newOwnAACTierEncoder(tier AudioTier) (AudioTierEncoder, error) {
	encoder, err := aacenc.NewEncoder(tier.Rate, tier.Channels, tier.Bitrate)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", tier.Name, err)
	}
	return &aacTierEncoder{tier: tier, close: func() {}, delay48: encoder.Delay() * AudioOutputRate / tier.Rate, encode: func(pcm []byte) ([]byte, error) {
		frames, err := encoder.Encode(bytesToSamples(pcm))
		var out []byte
		for _, frame := range frames {
			out = append(out, frame...)
		}
		return out, err
	}}, nil
}
