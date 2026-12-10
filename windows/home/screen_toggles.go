//go:build windows

package homewindows

import (
	"context"
	"sync"
	"time"

	"deskferry/internal/screenview"
)

// viewerToggleState tracks restoring the destination's saved toggles.
type viewerToggleState struct {
	mu sync.Mutex
	// layoutRestored: split view or full screen was put back once for this
	// viewer; later sessions (reconnects) keep what the person has now.
	layoutRestored bool
	// restoringZoom keeps the restored zoom from being saved again; ready
	// is set once the window's own setup (filling in the zoom box) is done,
	// so only the person's changes are saved.
	restoringZoom bool
	ready         bool
	zoomTimer     *time.Timer
}

// saveToggle changes one of this destination's saved toggles.
func (v *screenViewer) saveToggle(change func(*viewerToggles)) {
	if err := saveViewerToggle(v.cfg.SelectedDestination, change); err != nil {
		v.owner.appendLog("Could not save the Screen Viewer setting: %v.", err)
	}
}

// saveLayoutToggles remembers whether split view and full screen are on.
func (v *screenViewer) saveLayoutToggles() {
	split, fullscreen := v.split, v.mapped
	v.saveToggle(func(t *viewerToggles) {
		t.Split = boolOf(split)
		t.Fullscreen = boolOf(fullscreen)
	})
}

// saveZoomSoon remembers the zoom once it has stopped changing, so a pinch
// or wheel does not write the settings file at every step.
func (v *screenViewer) saveZoomSoon(value float64) {
	v.toggles.mu.Lock()
	defer v.toggles.mu.Unlock()
	if v.toggles.restoringZoom || !v.toggles.ready {
		return
	}
	if v.toggles.zoomTimer != nil {
		v.toggles.zoomTimer.Stop()
	}
	v.toggles.zoomTimer = time.AfterFunc(500*time.Millisecond, func() {
		v.saveToggle(func(t *viewerToggles) { t.Zoom = &value })
	})
}

// restoreWindowToggles puts back the choices that need no session: sound
// and zoom.
func (v *screenViewer) restoreWindowToggles() {
	defer func() {
		v.toggles.mu.Lock()
		v.toggles.ready = true
		v.toggles.mu.Unlock()
	}()
	toggles := loadViewerToggles(v.cfg.SelectedDestination)
	v.audio.mu.Lock()
	v.audio.soundOff = !toggles.on(toggles.Sound, true)
	v.audio.mu.Unlock()
	if toggles.Zoom != nil {
		v.toggles.mu.Lock()
		v.toggles.restoringZoom = true
		v.toggles.mu.Unlock()
		v.setZoom(*toggles.Zoom, true)
		v.toggles.mu.Lock()
		v.toggles.restoringZoom = false
		v.toggles.mu.Unlock()
	}
}

// restoreLayout puts back split view or full screen, once per viewer, when
// the first session's monitors are known. UI thread.
func (v *screenViewer) restoreLayout() {
	v.toggles.mu.Lock()
	done := v.toggles.layoutRestored
	v.toggles.layoutRestored = true
	v.toggles.mu.Unlock()
	if done || v.liveClient() == nil {
		return
	}
	toggles := loadViewerToggles(v.cfg.SelectedDestination)
	switch {
	case toggles.on(toggles.Fullscreen, false) && !v.mapped:
		v.enterFullscreen()
	case toggles.on(toggles.Split, false) && !v.split && !v.mapped:
		v.setSplit(true)
	}
}

// restoreSessionToggles puts back control, then the privacy screen and the
// microphone, which need control, at the start of each session. A choice the
// Work PC does not allow is skipped and stays saved.
func (v *screenViewer) restoreSessionToggles(client *screenview.LiveClient) {
	toggles := loadViewerToggles(v.cfg.SelectedDestination)
	if client.Legacy() {
		return
	}
	wantControl := toggles.on(toggles.Control, false)
	wantPrivacy := toggles.on(toggles.Privacy, false)
	wantMic := toggles.on(toggles.Microphone, false)
	if !wantControl && !wantPrivacy && !wantMic {
		return
	}
	if !client.Hello().ControlAllowed {
		v.setStatus("Live, view only: remote control is turned off in the Work PC's DeskFerry Work Services settings, so your saved control, privacy screen and microphone choices wait until it is allowed.")
		return
	}
	if wantControl && !v.controlling.Load() {
		v.setControlling(true)
	}
	if v.liveClient() != client {
		return
	}
	if wantPrivacy && client.HasCapability(screenview.CapabilityPrivacy) && !client.Status().Privacy {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		on, err := client.SetPrivacy(ctx, true)
		cancel()
		if err != nil {
			v.setStatus("Could not turn the privacy screen back on: " + err.Error())
		} else {
			v.privacyShown.Store(on)
			v.onUI(v.updateControlButtons)
		}
	}
	if wantMic && v.controlling.Load() && !v.micOn() && client.HasCapability(screenview.CapabilityMic) {
		v.startMic(false)
	}
}
