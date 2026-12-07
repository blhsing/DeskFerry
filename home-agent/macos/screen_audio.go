//go:build darwin

package main

import (
	"context"
	"errors"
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
