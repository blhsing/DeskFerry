//go:build windows

package homewindows

import (
	"context"
	"time"

	"deskferry/internal/screenview"
)

// togglePrivacy turns the Work PC's privacy screen on or off: its monitors
// look black and its speakers are muted for people near it, while this
// viewer still sees and hears everything.
func (v *screenViewer) togglePrivacy() {
	client := v.liveClient()
	if client == nil || !client.HasCapability(screenview.CapabilityPrivacy) {
		return
	}
	enable := !client.Status().Privacy
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		on, err := client.SetPrivacy(ctx, enable)
		cancel()
		if err == nil {
			v.saveToggle(func(t *viewerToggles) { t.Privacy = boolOf(on) })
		}
		switch {
		case err != nil:
			v.setStatus("Could not change the privacy screen: " + err.Error())
		case on:
			v.setStatus("Privacy screen on: the Work PC's monitors look black and its speakers are muted; its sharing banner stays visible.")
		default:
			v.setStatus("Privacy screen off: the Work PC's monitors and speakers are back.")
		}
		v.privacyShown.Store(on)
		v.onUI(v.updateControlButtons)
	}()
}

// followPrivacy updates the toolbar when the Work PC's privacy screen
// changes on its own, for example when another session ended it.
func (v *screenViewer) followPrivacy(client *screenview.LiveClient) {
	if on := client.Status().Privacy; on != v.privacyShown.Load() {
		v.privacyShown.Store(on)
		v.onUI(v.updateControlButtons)
	}
}
