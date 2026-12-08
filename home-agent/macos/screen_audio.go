//go:build darwin

package main

import (
	"context"
	"errors"
	"slices"
	"time"

	"deskferry/internal/screenview"
)

// Audio on the viewer socket: the Work PC's sound goes to the page as
// pageAudio messages, and while control is active the page may send its
// microphone back as pageMic messages.

// onStatus follows the session's status; the microphone ends with control.
func (s *macScreenSocket) onStatus(status screenview.Status) {
	if !status.ControlActive {
		s.mu.Lock()
		s.micOn = false
		s.mu.Unlock()
	}
	s.pushState()
}

// setSound turns the Work PC's sound on or off. The choice is remembered for
// later sessions, which the Work PC starts with sound on.
func (s *macScreenSocket) setSound(ctx context.Context, client *screenview.LiveClient, enable bool) {
	s.mu.Lock()
	s.soundOff = !enable
	s.mu.Unlock()
	if client == nil || client.Legacy() || !client.HasCapability(screenview.CapabilityAudio) {
		s.pushState()
		return
	}
	go func() {
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := client.SetAudio(callCtx, enable); err != nil && s.currentClient() == client {
			s.failFor("sound", err)
		}
		s.pushState()
	}()
}

// setMic asks the Work PC to start or stop playing this page's microphone.
// It works only while control is active.
func (s *macScreenSocket) setMic(ctx context.Context, client *screenview.LiveClient, enable bool) {
	if client == nil {
		s.setMicOn(nil, false)
		if enable {
			s.failFor("mic", errors.New("the screen is not connected"))
		}
		s.pushState()
		return
	}
	if !enable {
		// Stop forwarding at once; late chunks from the page are dropped.
		s.setMicOn(client, false)
	}
	go func() {
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		err := client.SetMic(callCtx, enable)
		if enable {
			s.setMicOn(client, err == nil && client.Status().ControlActive)
		}
		if err != nil && s.currentClient() == client {
			s.failFor("mic", err)
		}
		s.pushState()
	}()
}

// setMicOn records whether the microphone is on for client's session; a
// result for a session that has since ended is ignored.
func (s *macScreenSocket) setMicOn(client *screenview.LiveClient, on bool) {
	s.mu.Lock()
	if client == nil || s.client == client {
		s.micOn = on
	}
	s.mu.Unlock()
}

// handleBinary takes a binary page message; the only one is microphone audio.
func (s *macScreenSocket) handleBinary(data []byte) {
	pcm, ok := parsePageMic(data)
	if !ok {
		return
	}
	s.mu.Lock()
	client, micOn := s.client, s.micOn
	s.mu.Unlock()
	if client == nil || !micOn {
		return
	}
	if err := client.SendMic(pcm); err != nil {
		s.setMicOn(client, false)
		s.failFor("mic", err)
		s.pushState()
	}
}

// forwardAudio relays the Work PC's sound to the page. It runs on the
// session reader, so it never blocks: sound that the page has turned off, or
// has no room for, is dropped rather than delayed.
func (s *macScreenSocket) forwardAudio(adts []byte) {
	s.mu.Lock()
	off := s.soundOff
	s.mu.Unlock()
	if off || len(adts) == 0 || len(s.send) >= pageAudioBacklog {
		return
	}
	select {
	case s.send <- pageMessage{binary: true, data: encodePageAudio(adts)}:
	default:
	}
}

// setAudioCodecs records the tier formats the page reported it decodes;
// they apply from the next screen session.
func (s *macScreenSocket) setAudioCodecs(codecs []string) {
	s.mu.Lock()
	s.audioCodecs = pageAudioCodecs(codecs)
	s.mu.Unlock()
}

// pageAudioCodecs keeps the known formats a page listed, once each.
func pageAudioCodecs(codecs []string) []string {
	var out []string
	for _, codec := range codecs {
		if (codec == screenview.AudioCodecFLAC || codec == screenview.AudioCodecAAC) && !slices.Contains(out, codec) {
			out = append(out, codec)
		}
	}
	return out
}

// audioQualities lists the sound quality choices for a page that decodes
// codecs: adaptive, then each tier it can decode, best first; none without
// adaptive audio.
func audioQualities(codecs []string) []string {
	if len(codecs) == 0 {
		return []string{}
	}
	out := []string{screenview.AudioQualityAdaptive}
	for _, tier := range screenview.AudioTiers {
		if slices.Contains(codecs, tier.Codec) {
			out = append(out, tier.Name)
		}
	}
	return out
}

// setAudioQuality records the page's sound quality choice and applies it to
// an adaptive session; later sessions apply it when they start.
func (s *macScreenSocket) setAudioQuality(ctx context.Context, client *screenview.LiveClient, tier string) {
	if tier == "" {
		tier = screenview.AudioQualityAdaptive
	}
	s.mu.Lock()
	changed := tier != s.audioQuality
	s.audioQuality = tier
	adaptive := client != nil && s.client == client && s.sessionAdaptive
	s.mu.Unlock()
	if !changed || !adaptive {
		s.pushState()
		return
	}
	go func() {
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := client.SetAudioQuality(callCtx, tier); err != nil && s.currentClient() == client {
			s.failFor("audio_quality", err)
		}
		s.pushState()
	}()
}

// audioRecordHandler returns the session's OnAudioRecord: adaptive audio
// only when the page decodes some tier formats.
func (s *macScreenSocket) audioRecordHandler(codecs []string) func([]byte) {
	if len(codecs) == 0 {
		return nil
	}
	return s.forwardAudioRecord
}

// forwardAudioRecord relays one tagged audio record to the page; like
// forwardAudio it never blocks and drops what the page cannot take.
func (s *macScreenSocket) forwardAudioRecord(record []byte) {
	s.mu.Lock()
	off := s.soundOff
	s.mu.Unlock()
	if off || len(record) < screenview.AudioRecordHeader || len(s.send) >= pageAudioBacklog {
		return
	}
	select {
	case s.send <- pageMessage{binary: true, data: encodePageAudioRecord(record)}:
	default:
	}
}

// encodePageAudioRecord frames a tagged audio record as a pageAudioRecord
// message.
func encodePageAudioRecord(record []byte) []byte {
	data := make([]byte, 1+len(record))
	data[0] = pageAudioRecord
	copy(data[1:], record)
	return data
}

// encodePageAudio frames ADTS AAC data as a pageAudio message.
func encodePageAudio(adts []byte) []byte {
	data := make([]byte, 1+len(adts))
	data[0] = pageAudio
	copy(data[1:], adts)
	return data
}

// parsePageMic returns the PCM of a pageMic message: a whole number of
// 16-bit samples, at most one second of audio.
func parsePageMic(data []byte) ([]byte, bool) {
	if len(data) < 3 || data[0] != pageMic {
		return nil, false
	}
	pcm := data[1:]
	if len(pcm)%2 != 0 || len(pcm) > screenview.MicRate*2 {
		return nil, false
	}
	return pcm, true
}
