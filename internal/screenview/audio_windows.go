//go:build windows

package screenview

import (
	"context"
	"strings"
	"time"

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

func (loopbackAudio) Run(ctx context.Context, deliver func(adts []byte)) error {
	format := winaudio.Format{Rate: workAudioRate, Channels: 2}
	encoder, err := mfcodec.NewAACEncoder(format.Rate, format.Channels, workAudioBitrate)
	if err != nil {
		return err
	}
	defer encoder.Close()
	// Loopback delivers nothing while nothing plays; the encoder then simply
	// waits, and the viewer's jitter buffer refills when sound resumes.
	for ctx.Err() == nil {
		err := winaudio.NewLoopback(format).Run(ctx, func(pcm []byte) {
			if frames, err := encoder.Encode(pcm); err == nil && len(frames) > 0 {
				deliver(frames)
			}
		})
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
