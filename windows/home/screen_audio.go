//go:build windows

package homewindows

import (
	"context"
	"sync"
	"time"

	"deskferry/internal/mfcodec"
	"deskferry/internal/screenview"
	"deskferry/internal/winaudio"
)

// viewerAudio plays the Work PC's sound and, while the viewer has control,
// sends this PC's microphone. The Work PC's sound arrives as ADTS AAC at 48
// kHz stereo; the microphone goes out as 16-bit mono PCM at MicRate.
type viewerAudio struct {
	mu        sync.Mutex
	decoder   *mfcodec.AACDecoder
	player    *winaudio.Player
	failed    bool
	soundOff  bool
	micCancel context.CancelFunc
}

const viewerAudioRate, viewerAudioChannels = 48000, 2

// onAudio decodes and plays one record. It runs on the session's reader, so
// it opens the decoder and output lazily and never blocks for long.
func (v *screenViewer) onAudio(adts []byte) {
	a := &v.audio
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.soundOff || a.failed {
		return
	}
	if a.decoder == nil {
		decoder, err := mfcodec.NewAACDecoder(viewerAudioRate, viewerAudioChannels)
		if err != nil {
			a.failed = true
			v.owner.appendLog("Screen viewer cannot decode the Work PC's sound: %v", err)
			return
		}
		player, err := winaudio.NewPlayer(winaudio.Format{Rate: viewerAudioRate, Channels: viewerAudioChannels}, winaudio.PlayerOptions{})
		if err != nil {
			decoder.Close()
			a.failed = true
			v.owner.appendLog("Screen viewer cannot play the Work PC's sound: %v", err)
			return
		}
		a.decoder, a.player = decoder, player
	}
	if pcm, err := a.decoder.Decode(adts); err == nil && len(pcm) > 0 {
		a.player.Write(pcm)
	}
}

// closeAudioOutput releases the decoder and output, for example when the
// session ends or the sound is turned off.
func (v *screenViewer) closeAudioOutput() {
	a := &v.audio
	a.mu.Lock()
	decoder, player := a.decoder, a.player
	a.decoder, a.player, a.failed = nil, nil, false
	a.mu.Unlock()
	if player != nil {
		player.Close()
	}
	if decoder != nil {
		decoder.Close()
	}
}

func (v *screenViewer) soundOn() bool {
	v.audio.mu.Lock()
	defer v.audio.mu.Unlock()
	return !v.audio.soundOff
}

// toggleSound turns the Work PC's sound on or off; off also stops it being
// sent, so it costs no bandwidth.
func (v *screenViewer) toggleSound() {
	v.audio.mu.Lock()
	v.audio.soundOff = !v.audio.soundOff
	off := v.audio.soundOff
	v.audio.mu.Unlock()
	if off {
		v.closeAudioOutput()
	}
	if client := v.liveClient(); client != nil && client.HasCapability(screenview.CapabilityAudio) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = client.SetAudio(ctx, !off)
		}()
	}
	v.updateControlButtons()
}

// applySoundSetting tells a new session the sound is off, if it is.
func (v *screenViewer) applySoundSetting(client *screenview.LiveClient) {
	if v.soundOn() || !client.HasCapability(screenview.CapabilityAudio) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = client.SetAudio(ctx, false)
}

func (v *screenViewer) micOn() bool {
	v.audio.mu.Lock()
	defer v.audio.mu.Unlock()
	return v.audio.micCancel != nil
}

// toggleMic starts or stops sending this PC's microphone.
func (v *screenViewer) toggleMic() {
	if v.micOn() {
		v.stopMic(true)
		return
	}
	client := v.liveClient()
	if client == nil || !v.controlling.Load() || !client.HasCapability(screenview.CapabilityMic) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := client.SetMic(ctx, true)
		cancel()
		if err != nil {
			v.setStatus("Could not send your microphone: " + err.Error())
			return
		}
		micCtx, micCancel := context.WithCancel(context.Background())
		v.audio.mu.Lock()
		v.audio.micCancel = micCancel
		v.audio.mu.Unlock()
		v.onUI(v.updateControlButtons)
		v.setStatus("Your microphone is the Work PC's microphone (VB-CABLE's \"CABLE Output\") while control lasts.")
		err = winaudio.NewMicrophone(winaudio.Format{Rate: screenview.MicRate, Channels: screenview.MicChannels}).Run(micCtx, func(pcm []byte) {
			_ = client.SendMic(pcm)
		})
		if err != nil && micCtx.Err() == nil {
			v.setStatus("Your microphone stopped: " + err.Error())
			v.stopMic(true)
		}
	}()
}

// stopMic stops sending the microphone; tell also tells the Work PC (not
// needed when control or the session has ended, which ends it there).
func (v *screenViewer) stopMic(tell bool) {
	v.audio.mu.Lock()
	cancel := v.audio.micCancel
	v.audio.micCancel = nil
	v.audio.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	if client := v.liveClient(); tell && client != nil {
		go func() {
			ctx, cancelCall := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelCall()
			_ = client.SetMic(ctx, false)
		}()
	}
	v.onUI(v.updateControlButtons)
}
