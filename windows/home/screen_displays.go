//go:build windows

package homewindows

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"deskferry/internal/screenview"
	"deskferry/windows/uikit"
)

// The Display list shares every monitor of the Work PC (the default) or one
// of them, remembered per destination.

const displayAllLabel = "All monitors"

// displayChoices returns the list's labels and the matching display IDs.
func displayChoices(displays []screenview.Display) ([]string, []string) {
	labels := []string{displayAllLabel}
	ids := []string{screenview.DisplayAll}
	for _, display := range displays {
		labels = append(labels, screenview.DisplayLabel(display))
		ids = append(ids, display.ID)
	}
	return labels, ids
}

// showDisplays fills the Display list from the session's monitors when they
// changed, and selects the shared one. It runs on the UI thread.
func (v *screenViewer) showDisplays(displays []screenview.Display, shared string) {
	if v.displayBox == nil {
		return
	}
	// The session refreshes this every second; touching the list while it is
	// open closes it under the pointer, so wait until it is closed.
	if v.displayBox.SendMessage(cbGetDroppedState, 0, 0) != 0 {
		return
	}
	key, _ := json.Marshal(displays)
	labels, ids := displayChoices(displays)
	v.zoomControlUpdating = true
	defer func() { v.zoomControlUpdating = false }()
	changed := string(key) != v.displayKey
	if changed {
		v.displayKey = string(key)
		v.displayIDs = ids
		_ = v.displayBox.SetModel(labels)
		widest := displayAllLabel
		for _, label := range labels {
			if len(label) > len(widest) {
				widest = label
			}
		}
		uikit.FitComboBox(v.displayBox, widest)
	}
	// While monitors are shown apart, the session shares all of them.
	if enabled := len(displays) > 1 && !v.split && !v.mapped; changed || enabled != v.displayEnabled {
		v.displayEnabled = enabled
		v.displayBox.SetEnabled(enabled)
	}
	if !changed && strings.EqualFold(shared, v.displayShared) {
		return
	}
	v.displayShared = shared
	for index, id := range v.displayIDs {
		if strings.EqualFold(id, shared) {
			_ = v.displayBox.SetCurrentIndex(index)
		}
	}
}

// cbGetDroppedState asks a combo box whether its list is open.
const cbGetDroppedState = 0x0157

// applyDisplaySelection remembers the chosen monitor and tells the Work PC.
func (v *screenViewer) applyDisplaySelection() {
	if v.displayBox == nil || v.zoomControlUpdating {
		return
	}
	index := v.displayBox.CurrentIndex()
	if index < 0 || index >= len(v.displayIDs) {
		return
	}
	id := v.displayIDs[index]
	if err := saveViewerDisplay(v.cfg.SelectedDestination, id); err != nil {
		v.setStatus("Could not save the display choice: " + err.Error())
	}
	if client := v.liveClient(); client != nil {
		go v.sendDisplay(client, id)
	}
}

// sendDisplay shares id on the session's Work PC.
func (v *screenViewer) sendDisplay(client *screenview.LiveClient, id string) {
	if !client.HasCapability(screenview.CapabilityDisplays) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	shared, err := client.SetDisplay(ctx, id)
	if err != nil {
		v.setStatus(fmt.Sprintf("The Work PC cannot show that display: %v", err))
		return
	}
	displays, _ := client.Displays()
	v.onUI(func() { v.showDisplays(displays, shared) })
}

// startDisplays shows the session's monitors and shares the remembered one.
func (v *screenViewer) startDisplays(client *screenview.LiveClient) {
	if !client.HasCapability(screenview.CapabilityDisplays) {
		v.onUI(func() {
			if v.displayBox != nil {
				v.displayKey = ""
				v.displayIDs = nil
				_ = v.displayBox.SetModel([]string{displayAllLabel})
				_ = v.displayBox.SetCurrentIndex(0)
				v.displayBox.SetEnabled(false)
			}
		})
		return
	}
	displays, shared := client.Displays()
	v.onUI(func() { v.showDisplays(displays, shared) })
	v.onUI(v.restoreLayout)
	if wanted := loadViewerDisplay(v.cfg.SelectedDestination); !strings.EqualFold(wanted, shared) {
		v.sendDisplay(client, wanted)
	}
}

// refreshDisplays follows monitors added, removed or chosen elsewhere.
func (v *screenViewer) refreshDisplays(client *screenview.LiveClient) {
	if !client.HasCapability(screenview.CapabilityDisplays) {
		return
	}
	displays, shared := client.Displays()
	v.onUI(func() { v.showDisplays(displays, shared) })
}
