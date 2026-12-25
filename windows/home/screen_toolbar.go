//go:build windows

package homewindows

import (
	"deskferry/internal/screenview"
	"deskferry/windows/uikit"
)

// The Screen Viewer's toolbar is one row of icon buttons in four groups:
// session (Start/Stop), control and input (Take control, Ctrl+Alt+Del, Sync
// clipboard), media (Sound, Microphone) and view (Zoom, Min fps, Full screen,
// Save PNG). Every button's tooltip names it, says what it does and, when it
// is unavailable, says why.

// toolbarState is everything the toolbar's look depends on.
type toolbarState struct {
	running        bool // a session, or reconnecting to one, is running
	connected      bool // a session with the Work PC is established
	legacy         bool // the Work PC only offers the read-only legacy stream
	controlAllowed bool // the Work PC permits remote control
	controlling    bool
	canSyncClip    bool // the Work PC has the clipboard_sync capability
	canSound       bool // the Work PC has the audio capability
	canMic         bool // the Work PC has the mic capability
	canPrivacy     bool // the Work PC has the privacy capability
	privacy        bool // its privacy screen is on
	clipboardSync  bool
	sound          bool
	mic            bool
	fullscreen     bool
	split          bool
	monitors       int  // the Work PC's monitors this session can show apart
	canGather      bool // the Work PC has the gather_windows capability
}

// toolbarButton is how one toolbar button looks in a state.
type toolbarButton struct {
	icon    uikit.Icon
	name    string // accessible name
	tip     string
	enabled bool
	checked bool // a toggle that is on
}

// toolbarButtons is the look of every state-dependent toolbar button.
type toolbarButtons struct {
	live, control, cad, clipboardSync, sound, mic, privacy, fullscreen, split, gather toolbarButton
}

const (
	clipboardSyncDetail = "While you have control, the clipboard is copied in both directions: what you copy here goes to the Work PC, and what is copied there comes here (text, images, files, Excel cells)."
	soundDetail         = "Play the Work PC's sound on this PC."
	micDetail           = "While you have control, send this PC's microphone as the Work PC's microphone (needs VB-CABLE on the Work PC)."
	privacyDetail       = "Make the Work PC's monitors look black and mute its speakers for people near it, while you still see and hear everything. Its sharing banner stays visible, and it ends with the session."
)

// toolbarTip composes a tooltip: the button's name and state, what it does,
// and why it is unavailable (empty when it is available).
func toolbarTip(title, detail, unavailable string) string {
	text := title
	if detail != "" {
		text += "\r\n" + detail
	}
	if unavailable != "" {
		text += "\r\nNot available: " + unavailable
	}
	return text
}

// liveUnavailable says why nothing that needs a live session works, or "".
func (s toolbarState) liveUnavailable() string {
	switch {
	case !s.connected:
		return "the Work PC's screen is not connected."
	case s.legacy:
		return "the Work PC runs an older DeskFerry that only shows its screen."
	}
	return ""
}

// controlUnavailable says why this viewer cannot take control, or "".
func (s toolbarState) controlUnavailable() string {
	if reason := s.liveUnavailable(); reason != "" {
		return reason
	}
	if !s.controlAllowed {
		return "remote control is turned off in the Work PC's DeskFerry Work Services settings."
	}
	return ""
}

// inControlUnavailable says why something that needs control does not work,
// or "".
func (s toolbarState) inControlUnavailable() string {
	if reason := s.controlUnavailable(); reason != "" {
		return reason
	}
	if !s.controlling {
		return "take control first."
	}
	return ""
}

// buttons returns the look of the toolbar in this state.
func (s toolbarState) buttons() toolbarButtons {
	var view toolbarButtons

	view.live = toolbarButton{icon: uikit.IconPlay, name: "Start", tip: toolbarTip("Start", "View the Work PC's screen again.", ""), enabled: true}
	if s.running {
		view.live = toolbarButton{icon: uikit.IconStop, name: "Stop", tip: toolbarTip("Stop", "Stop viewing the Work PC's screen.", ""), enabled: true}
	}

	reason := s.controlUnavailable()
	view.control = toolbarButton{
		icon: uikit.IconPointer, name: "Take control", enabled: reason == "",
		tip: toolbarTip("Take control", "Use this PC's mouse and keyboard on the Work PC. Press Ctrl+Alt+Shift+C to release it.", reason),
	}
	if s.controlling {
		view.control.name, view.control.checked = "Release control", true
		view.control.tip = toolbarTip("Release control (Ctrl+Alt+Shift+C)", "Stop using this PC's mouse and keyboard on the Work PC.", reason)
	}

	reason = s.inControlUnavailable()
	view.cad = toolbarButton{
		icon: uikit.IconKeyboard, name: "Send Ctrl+Alt+Del", enabled: reason == "",
		tip: toolbarTip("Send Ctrl+Alt+Del", "Send Ctrl+Alt+Del to the Work PC.", reason),
	}

	reason = s.liveUnavailable()
	if reason == "" && !s.canSyncClip {
		reason = "the Work PC's DeskFerry is too old to sync the clipboard."
	}
	if reason == "" {
		reason = s.inControlUnavailable()
	}
	view.clipboardSync = toolbarButton{
		icon: uikit.IconClipboardSyncOff, name: "Sync clipboard", enabled: reason == "", checked: s.clipboardSync,
		tip: toolbarTip("Sync clipboard: "+onOff(s.clipboardSync), clipboardSyncDetail, reason),
	}
	if s.clipboardSync {
		view.clipboardSync.icon = uikit.IconClipboardSync
	}

	reason = s.liveUnavailable()
	if reason == "" && !s.canSound {
		reason = "the Work PC's DeskFerry does not send its sound."
	}
	view.sound = toolbarButton{
		icon: uikit.IconSpeakerOff, name: "Sound", enabled: reason == "", checked: s.sound,
		tip: toolbarTip("Sound: "+onOff(s.sound), soundDetail, reason),
	}
	if s.sound {
		view.sound.icon = uikit.IconSpeaker
	}

	reason = s.liveUnavailable()
	if reason == "" && !s.canMic {
		reason = "the Work PC does not offer a remote microphone (it needs VB-CABLE and a current DeskFerry)."
	}
	if reason == "" {
		reason = s.inControlUnavailable()
	}
	view.mic = toolbarButton{
		icon: uikit.IconMicrophoneOff, name: "Microphone", enabled: reason == "", checked: s.mic,
		tip: toolbarTip("Microphone: "+onOff(s.mic), micDetail, reason),
	}
	if s.mic {
		view.mic.icon = uikit.IconMicrophone
	}

	reason = s.liveUnavailable()
	if reason == "" && !s.controlAllowed {
		reason = "remote control is turned off in the Work PC's DeskFerry Work Services settings."
	}
	if reason == "" && !s.canPrivacy {
		reason = "the Work PC's DeskFerry has no privacy screen (it needs a current DeskFerry on Windows 10 2004 or later)."
	}
	view.privacy = toolbarButton{
		icon: uikit.IconPrivacyOff, name: "Privacy screen", enabled: reason == "", checked: s.privacy,
		tip: toolbarTip("Privacy screen: "+onOff(s.privacy), privacyDetail, reason),
	}
	if s.privacy {
		view.privacy.icon = uikit.IconPrivacy
	}

	view.fullscreen = toolbarButton{icon: uikit.IconFullScreen, name: "Full screen", enabled: true,
		tip: toolbarTip("Full screen", "Show the Work PC full screen on this PC's monitors, as chosen in Monitors. Ctrl+Alt+Shift+F starts and ends it, even while you are in control.", "")}
	if s.fullscreen {
		view.fullscreen = toolbarButton{icon: uikit.IconFullScreenExit, name: "Exit full screen", tip: toolbarTip("Exit full screen (Ctrl+Alt+Shift+F)", "", ""), enabled: true, checked: true}
	}

	reason = s.liveUnavailable()
	if reason == "" && s.monitors < 2 {
		reason = "the Work PC shows one monitor (or runs an older DeskFerry)."
	}
	view.split = toolbarButton{icon: uikit.IconSplit, name: "Split monitors", enabled: reason == "" && !s.fullscreen, checked: s.split,
		tip: toolbarTip("Split monitors: "+onOff(s.split), "Show each of the Work PC's monitors in a window of its own.", reason)}

	if reason == "" && !s.canGather && s.controlAllowed {
		reason = "the Work PC's DeskFerry is too old to move windows between its monitors."
	}
	if reason == "" {
		reason = s.inControlUnavailable()
	}
	view.gather = toolbarButton{icon: uikit.IconGather, name: "Gather windows", enabled: reason == "",
		tip: toolbarTip("Gather windows", "Move the windows on the Work PC's other monitors to the one you are viewing, shrinking those that do not fit.", reason)}
	return view
}

// toolbarState reads the viewer's current state for the toolbar.
func (v *screenViewer) toolbarState() toolbarState {
	v.mu.Lock()
	running := v.cancel != nil
	client := v.client
	v.mu.Unlock()
	state := toolbarState{
		running:        running,
		controlAllowed: v.controlAllowed.Load(),
		controlling:    v.controlling.Load(),
		clipboardSync:  v.clipboardSyncOn(),
		sound:          v.soundOn(),
		mic:            v.micOn(),
		fullscreen:     v.mapped,
		split:          v.split,
		monitors:       len(v.workDisplays()),
	}
	if client != nil {
		state.connected = true
		state.legacy = client.Legacy()
		state.canSyncClip = client.HasCapability(screenview.CapabilityClipboardSync)
		state.canSound = client.HasCapability(screenview.CapabilityAudio)
		state.canMic = client.HasCapability(screenview.CapabilityMic)
		state.canPrivacy = client.HasCapability(screenview.CapabilityPrivacy)
		state.privacy = client.Status().Privacy
		state.canGather = client.HasCapability(screenview.CapabilityGatherWindows)
	}
	return state
}

// updateControlButtons shows the viewer's current state on the toolbar. It
// runs on the UI thread.
func (v *screenViewer) updateControlButtons() {
	v.showToolbar(v.toolbarState().buttons())
}

// showToolbar applies a look to the toolbar's buttons.
func (v *screenViewer) showToolbar(view toolbarButtons) {
	for _, item := range []struct {
		button *uikit.IconButton
		look   toolbarButton
	}{
		{v.liveButton, view.live},
		{v.control, view.control},
		{v.cadButton, view.cad},
		{v.clipSync, view.clipboardSync},
		{v.soundButton, view.sound},
		{v.micButton, view.mic},
		{v.privacyButton, view.privacy},
		{v.fullButton, view.fullscreen},
		{v.splitButton, view.split},
		{v.gatherButton, view.gather},
	} {
		if item.button == nil {
			continue
		}
		item.button.SetIcon(item.look.icon)
		item.button.SetName(item.look.name)
		item.button.SetChecked(item.look.checked)
		item.button.SetEnabled(item.look.enabled)
		_ = item.button.SetToolTipText(item.look.tip)
	}
	// The floating bar in full screen shows the same state.
	if bar := v.bar; bar != nil {
		for _, item := range []struct {
			button *uikit.IconButton
			look   toolbarButton
		}{
			{bar.live, view.live}, {bar.control, view.control}, {bar.cad, view.cad}, {bar.clipSync, view.clipboardSync},
			{bar.sound, view.sound}, {bar.mic, view.mic}, {bar.privacy, view.privacy}, {bar.fullscreen, view.fullscreen},
			{bar.gather, view.gather},
		} {
			if item.button == nil {
				continue
			}
			item.button.SetIcon(item.look.icon)
			item.button.SetName(item.look.name)
			item.button.SetChecked(item.look.checked)
			item.button.SetEnabled(item.look.enabled)
			_ = item.button.SetToolTipText(item.look.tip)
		}
	}
}

// clipboardSyncOn reports whether the Sync clipboard toggle is on. The
// choice is remembered for every destination.
func (v *screenViewer) clipboardSyncOn() bool { return v.autoCopyOn() }

// toggleClipboardSync is the Sync clipboard button: it turns clipboard sync
// on or off and remembers the choice.
func (v *screenViewer) toggleClipboardSync() { v.toggleAutoCopy() }
