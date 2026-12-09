//go:build windows

package homewindows

import (
	"context"
	"fmt"
	"strings"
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
	receiver  *screenview.AudioReceiver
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

// viewerAudioCodecs are the formats this viewer decodes; the Work PC picks
// among them as the connection allows.
var viewerAudioCodecs = []string{screenview.AudioCodecFLAC, screenview.AudioCodecAAC}

// onAudioRecord plays one tagged audio record. The receiver lines up and
// crossfades the streams when the Work PC changes audio quality.
func (v *screenViewer) onAudioRecord(record []byte) {
	a := &v.audio
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.soundOff || a.failed {
		return
	}
	if a.receiver == nil {
		player, err := winaudio.NewPlayer(winaudio.Format{Rate: screenview.AudioOutputRate, Channels: screenview.AudioOutputChannels}, winaudio.PlayerOptions{})
		if err != nil {
			a.failed = true
			v.owner.appendLog("Screen viewer cannot play the Work PC's sound: %v", err)
			return
		}
		a.player = player
		a.receiver = screenview.NewAudioReceiver(newViewerAudioDecoder, player.Write)
	}
	if err := a.receiver.Add(record); err != nil {
		v.owner.appendLog("Screen viewer could not decode the Work PC's sound: %v", err)
	}
}

// newViewerAudioDecoder opens a decoder for a stream from its first record.
func newViewerAudioDecoder(tag byte, data []byte) (screenview.AudioStreamDecoder, error) {
	switch tag {
	case screenview.AudioTagFLACConfig:
		return screenview.NewFLACStreamDecoder(data)
	case screenview.AudioTagAAC:
		rate, channels, err := screenview.ADTSFormat(data)
		if err != nil {
			return nil, err
		}
		decoder, err := mfcodec.NewAACDecoder(rate, channels)
		if err != nil {
			return nil, err
		}
		return &aacStreamDecoder{decoder: decoder, rate: rate, channels: channels}, nil
	}
	return nil, fmt.Errorf("audio stream starts with record tag %d", tag)
}

type aacStreamDecoder struct {
	decoder        *mfcodec.AACDecoder
	rate, channels int
}

func (d *aacStreamDecoder) Decode(tag byte, data []byte) ([]byte, int, int, error) {
	pcm, err := d.decoder.Decode(data)
	return pcm, d.rate, d.channels, err
}

func (d *aacStreamDecoder) Close() { d.decoder.Close() }

// closeAudioOutput releases the decoder and output, for example when the
// session ends or the sound is turned off.
func (v *screenViewer) closeAudioOutput() {
	a := &v.audio
	a.mu.Lock()
	decoder, player, receiver := a.decoder, a.player, a.receiver
	a.decoder, a.player, a.receiver, a.failed = nil, nil, nil, false
	a.mu.Unlock()
	if receiver != nil {
		receiver.Close()
	}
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
	v.saveToggle(func(t *viewerToggles) { t.Sound = boolOf(!off) })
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
		v.saveToggle(func(t *viewerToggles) { t.Microphone = boolOf(false) })
		return
	}
	v.startMic(true)
}

// startMic sends this PC's microphone while in control; save remembers the
// choice when the person turned it on.
func (v *screenViewer) startMic(save bool) {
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
		if save {
			v.saveToggle(func(t *viewerToggles) { t.Microphone = boolOf(true) })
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

// soundQualityAdaptive is the Sound choice that follows the connection.
const soundQualityAdaptive = "Adaptive"

// soundQualityChoices lists Adaptive and every audio tier, best first.
func soundQualityChoices() []string {
	choices := []string{soundQualityAdaptive}
	for _, tier := range screenview.AudioTiers {
		choices = append(choices, tier.Name)
	}
	return choices
}

func (v *screenViewer) showSoundQuality() {
	if v.qualityBox == nil {
		return
	}
	if v.audioPin == "" {
		v.audioPin = loadViewerSoundQuality(v.cfg.SelectedDestination)
	}
	v.zoomControlUpdating = true
	for index, choice := range soundQualityChoices() {
		if choice == v.audioPin {
			_ = v.qualityBox.SetCurrentIndex(index)
		}
	}
	v.zoomControlUpdating = false
}

// applySoundQuality remembers the chosen sound quality and tells the Work PC.
func (v *screenViewer) applySoundQuality() {
	if v.qualityBox == nil || v.zoomControlUpdating {
		return
	}
	choice := ""
	for _, candidate := range soundQualityChoices() {
		if strings.EqualFold(strings.TrimSpace(v.qualityBox.Text()), candidate) {
			choice = candidate
		}
	}
	if choice == "" {
		v.setStatus("Choose a sound quality from the list.")
		v.showSoundQuality()
		return
	}
	if choice == v.audioPin {
		v.showSoundQuality()
		return
	}
	v.audioPin = choice
	if err := saveViewerSoundQuality(v.cfg.SelectedDestination, choice); err != nil {
		v.setStatus("Could not save the sound quality: " + err.Error())
	}
	if client := v.liveClient(); client != nil {
		go v.sendSoundQuality(client)
	}
}

// sendSoundQuality applies the chosen sound quality to a session.
func (v *screenViewer) sendSoundQuality(client *screenview.LiveClient) {
	choice := v.audioPin
	if choice == "" {
		choice = loadViewerSoundQuality(v.cfg.SelectedDestination)
	}
	tier := choice
	if choice == soundQualityAdaptive {
		tier = screenview.AudioQualityAdaptive
	}
	if !client.HasCapability(screenview.CapabilityAudio) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.SetAudioQuality(ctx, tier); err != nil {
		v.setStatus(fmt.Sprintf("The Work PC cannot play %s sound: %v", choice, err))
		return
	}
	if choice != soundQualityAdaptive {
		v.setStatus("Sound quality: " + choice + ".")
	}
}
