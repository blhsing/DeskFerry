package screenview

import (
	"context"
	"sync"
)

// Audio in live sessions. The Work PC streams the sound it plays as ADTS
// AAC-LC frames in audio records; with control active, a viewer can stream
// its microphone as 16-bit PCM in mic records, which the Work PC plays into a
// virtual microphone (VB-CABLE) so its apps hear it.

// FeatureAudio in a request says the client plays ADTS AAC audio records.
const FeatureAudio = "audio"

// Capabilities in the hello: the Work PC streams its sound, or takes a mic.
const (
	CapabilityAudio = "audio"
	CapabilityMic   = "mic"
)

// Mic records carry 16-bit little-endian mono PCM at MicRate.
const (
	MicRate     = 16000
	MicChannels = 1
	// maxMicRecord bounds one mic record (one second of audio).
	maxMicRecord = MicRate * 2
)

// Secure record types for audio; see docs/screen-live-protocol.md.
const (
	recAudio byte = 0x14 // Work to client: ADTS AAC frames
	recMic   byte = 0x15 // client to Work: 16-bit PCM, mono, MicRate
)

// AudioSource streams a PC's sound as ADTS AAC frames until ctx ends.
type AudioSource interface {
	Run(ctx context.Context, deliver func(adts []byte)) error
}

// AudioSourceFactory opens the Work PC's sound.
type AudioSourceFactory func() (AudioSource, error)

// MicSink plays microphone PCM into the Work PC's virtual microphone.
type MicSink interface {
	Write(pcm []byte)
	Close()
}

// MicSinkFactory opens the virtual microphone; it fails when none exists.
type MicSinkFactory func() (MicSink, error)

// audioState is a session's audio: the outgoing sound and the incoming mic.
type audioState struct {
	mu        sync.Mutex
	cancel    context.CancelFunc
	mic       MicSink
	micActive bool
}

func (s *liveServer) audioWanted() bool {
	return s.opts.Audio != nil && hasFeature(s.request.Features, FeatureAudio)
}

// setAudio starts or stops streaming the Work PC's sound to the client.
func (s *liveServer) setAudio(ctx context.Context, enable bool) error {
	s.audio.mu.Lock()
	defer s.audio.mu.Unlock()
	if !enable || !s.audioWanted() {
		if s.audio.cancel != nil {
			s.audio.cancel()
			s.audio.cancel = nil
		}
		if enable {
			return commandError("unsupported", "this Work PC or viewer does not stream audio")
		}
		return nil
	}
	if s.audio.cancel != nil {
		return nil
	}
	source, err := s.opts.Audio()
	if err != nil {
		s.logf("screen audio unavailable: %v", err)
		return commandError("failed", "the Work PC's sound cannot be captured: %v", err)
	}
	audioCtx, cancel := context.WithCancel(ctx)
	s.audio.cancel = cancel
	go func() {
		var err error
		if pcm, ok := source.(PCMAudioSource); ok && len(s.request.AudioCodecs) > 0 && s.opts.AudioEncoders != nil {
			// The viewer decodes several formats: adapt quality to the link.
			err = s.runAdaptiveAudio(audioCtx, pcm)
		} else {
			err = source.Run(audioCtx, func(adts []byte) {
				if len(adts) > 0 {
					s.outbox.sendUrgent(recAudio, adts)
				}
			})
		}
		if err != nil && audioCtx.Err() == nil {
			s.logf("screen audio stopped: %v", err)
		}
	}()
	s.logf("screen audio started for client=%s name=%q", s.request.Client, s.request.Name)
	return nil
}

// setMic opens or closes the virtual microphone. It needs control.
func (s *liveServer) setMic(enable bool) error {
	s.audio.mu.Lock()
	if !enable {
		changed := s.closeMicLocked()
		s.audio.mu.Unlock()
		if changed {
			s.notifyState(false)
		}
		return nil
	}
	if !s.controlActive.Load() {
		s.audio.mu.Unlock()
		return commandError("control_not_enabled", "take control before sending your microphone")
	}
	if s.opts.Mic == nil {
		s.audio.mu.Unlock()
		return commandError("unsupported", "this Work PC has no remote microphone; install VB-CABLE in DeskFerry Work Services")
	}
	if s.audio.micActive {
		s.audio.mu.Unlock()
		return nil
	}
	sink, err := s.opts.Mic()
	if err != nil {
		s.audio.mu.Unlock()
		return commandError("failed", "the Work PC's remote microphone is not available: %v", err)
	}
	s.audio.mic, s.audio.micActive = sink, true
	s.audio.mu.Unlock()
	s.logf("screen microphone started from client=%s name=%q", s.request.Client, s.request.Name)
	s.notifyState(false)
	return nil
}

// closeMicLocked closes the microphone; it reports whether it was open.
func (s *liveServer) closeMicLocked() bool {
	if !s.audio.micActive {
		return false
	}
	if s.audio.mic != nil {
		s.audio.mic.Close()
	}
	s.audio.mic, s.audio.micActive = nil, false
	s.logf("screen microphone stopped")
	return true
}

func (s *liveServer) micActive() bool {
	s.audio.mu.Lock()
	defer s.audio.mu.Unlock()
	return s.audio.micActive
}

// handleMic plays a mic record; it is dropped without control or an open mic.
func (s *liveServer) handleMic(pcm []byte) {
	if len(pcm) == 0 || len(pcm) > maxMicRecord || len(pcm)%2 != 0 || !s.controlActive.Load() {
		return
	}
	s.audio.mu.Lock()
	sink := s.audio.mic
	s.audio.mu.Unlock()
	if sink != nil {
		sink.Write(pcm)
	}
}

// stopAudio ends both directions when the session ends.
func (s *liveServer) stopAudio() {
	s.audio.mu.Lock()
	if s.audio.cancel != nil {
		s.audio.cancel()
		s.audio.cancel = nil
	}
	s.closeMicLocked()
	s.audio.mu.Unlock()
}
