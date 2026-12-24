//go:build windows

package homewindows

import (
	"strings"
	"testing"

	"deskferry/windows/uikit"
)

func (b toolbarButtons) all() map[string]toolbarButton {
	return map[string]toolbarButton{
		"live": b.live, "control": b.control, "cad": b.cad, "clipboard sync": b.clipboardSync,
		"sound": b.sound, "mic": b.mic, "full screen": b.fullscreen, "split": b.split, "gather": b.gather,
	}
}

func TestToolbarButtonsExplainThemselves(t *testing.T) {
	controlling := toolbarState{running: true, connected: true, controlAllowed: true, controlling: true, canSyncClip: true, canSound: true, canMic: true, clipboardSync: true, sound: true}
	viewing := controlling
	viewing.controlling = false
	legacy := toolbarState{running: true, connected: true, legacy: true, clipboardSync: true, sound: true}
	states := map[string]toolbarState{
		"stopped": {clipboardSync: true, sound: true}, "connecting": {running: true}, "viewing": viewing, "controlling": controlling, "legacy": legacy,
	}
	for label, state := range states {
		for name, button := range state.buttons().all() {
			if button.name == "" || button.icon.Empty() {
				t.Errorf("%s/%s: no accessible name or no icon", label, name)
			}
			if !strings.HasPrefix(button.tip, strings.SplitN(button.name, " (", 2)[0]) {
				t.Errorf("%s/%s: tooltip %q does not start with the name %q", label, name, button.tip, button.name)
			}
			if explains := strings.Contains(button.tip, "Not available: "); explains == button.enabled {
				t.Errorf("%s/%s: enabled=%t but tooltip %q", label, name, button.enabled, button.tip)
			}
		}
	}
}

func TestToolbarButtonStates(t *testing.T) {
	full := toolbarState{running: true, connected: true, controlAllowed: true, canSyncClip: true, canSound: true, canMic: true, clipboardSync: true, sound: true}
	with := func(change func(*toolbarState)) toolbarButtons {
		state := full
		change(&state)
		return state.buttons()
	}

	stopped := toolbarState{clipboardSync: true, sound: true}.buttons()
	if stopped.live.name != "Start" || stopped.live.icon.Name() != uikit.IconPlay.Name() || !stopped.live.enabled {
		t.Errorf("stopped: live button %+v, want an enabled Start", stopped.live)
	}
	for name, button := range stopped.all() {
		if name != "live" && name != "full screen" && button.enabled {
			t.Errorf("stopped: %s must be disabled without a session", name)
		}
	}
	if !stopped.clipboardSync.checked || !stopped.sound.checked {
		t.Error("stopped: the remembered Sync clipboard and Sound choices must stay visible while disabled")
	}

	viewing := full.buttons()
	if viewing.live.name != "Stop" || viewing.live.icon.Name() != uikit.IconStop.Name() {
		t.Errorf("viewing: live button %+v, want Stop", viewing.live)
	}
	if !viewing.control.enabled || viewing.control.checked || viewing.control.name != "Take control" {
		t.Errorf("viewing: control %+v, want an enabled, unchecked Take control", viewing.control)
	}
	if viewing.cad.enabled || viewing.clipboardSync.enabled || viewing.mic.enabled {
		t.Error("viewing: Ctrl+Alt+Del, Sync clipboard and Microphone need control")
	}
	if !strings.Contains(viewing.clipboardSync.tip, "take control first") {
		t.Errorf("viewing: Sync clipboard tooltip %q must say to take control", viewing.clipboardSync.tip)
	}
	if !viewing.sound.enabled || !viewing.sound.checked || viewing.sound.icon.Name() != uikit.IconSpeaker.Name() {
		t.Errorf("viewing: sound %+v, want enabled and on", viewing.sound)
	}

	controlling := with(func(s *toolbarState) { s.controlling = true })
	if !controlling.control.checked || controlling.control.name != "Release control" {
		t.Errorf("controlling: control %+v, want a checked Release control", controlling.control)
	}
	if !controlling.cad.enabled || !controlling.clipboardSync.enabled || !controlling.mic.enabled {
		t.Error("controlling: Ctrl+Alt+Del, Sync clipboard and Microphone must be enabled")
	}
	if !controlling.clipboardSync.checked || controlling.clipboardSync.icon.Name() != uikit.IconClipboardSync.Name() {
		t.Errorf("controlling: Sync clipboard %+v, want on", controlling.clipboardSync)
	}
	for _, phrase := range []string{"both directions", "what you copy here goes to the Work PC", "what is copied there comes here", "text, images, files, Excel cells"} {
		if !strings.Contains(controlling.clipboardSync.tip, phrase) {
			t.Errorf("Sync clipboard tooltip %q does not say %q", controlling.clipboardSync.tip, phrase)
		}
	}
	if controlling.mic.checked || controlling.mic.icon.Name() != uikit.IconMicrophoneOff.Name() {
		t.Errorf("controlling: microphone %+v, want off", controlling.mic)
	}

	off := with(func(s *toolbarState) { s.controlling, s.clipboardSync, s.sound, s.mic = true, false, false, true })
	if off.clipboardSync.checked || off.clipboardSync.icon.Name() != uikit.IconClipboardSyncOff.Name() || !strings.HasPrefix(off.clipboardSync.tip, "Sync clipboard: off") {
		t.Errorf("Sync clipboard off: %+v", off.clipboardSync)
	}
	if off.sound.checked || off.sound.icon.Name() != uikit.IconSpeakerOff.Name() {
		t.Errorf("sound off: %+v", off.sound)
	}
	if !off.mic.checked || off.mic.icon.Name() != uikit.IconMicrophone.Name() {
		t.Errorf("microphone on: %+v", off.mic)
	}

	for _, test := range []struct {
		label  string
		change func(*toolbarState)
		button func(toolbarButtons) toolbarButton
		reason string
	}{
		{"no clipboard sync", func(s *toolbarState) { s.controlling, s.canSyncClip = true, false }, func(b toolbarButtons) toolbarButton { return b.clipboardSync }, "too old to sync the clipboard"},
		{"no sound", func(s *toolbarState) { s.canSound = false }, func(b toolbarButtons) toolbarButton { return b.sound }, "does not send its sound"},
		{"no microphone", func(s *toolbarState) { s.controlling, s.canMic = true, false }, func(b toolbarButtons) toolbarButton { return b.mic }, "VB-CABLE"},
		{"control off", func(s *toolbarState) { s.controlAllowed = false }, func(b toolbarButtons) toolbarButton { return b.control }, "Work Services settings"},
		{"control off, clipboard", func(s *toolbarState) { s.controlAllowed = false }, func(b toolbarButtons) toolbarButton { return b.clipboardSync }, "Work Services settings"},
		{"legacy", func(s *toolbarState) { s.legacy = true }, func(b toolbarButtons) toolbarButton { return b.control }, "older DeskFerry"},
		{"disconnected", func(s *toolbarState) { s.connected = false }, func(b toolbarButtons) toolbarButton { return b.sound }, "not connected"},
	} {
		button := test.button(with(test.change))
		if button.enabled || !strings.Contains(button.tip, test.reason) {
			t.Errorf("%s: %+v, want disabled with a tooltip that says %q", test.label, button, test.reason)
		}
	}

	fullscreen := with(func(s *toolbarState) { s.fullscreen = true }).fullscreen
	if !fullscreen.checked || fullscreen.name != "Exit full screen" || fullscreen.icon.Name() != uikit.IconFullScreenExit.Name() {
		t.Errorf("full screen: %+v", fullscreen)
	}
}
