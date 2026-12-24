//go:build windows

package homewindows

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"deskferry/internal/screenview"
	"deskferry/windows/uikit"

	"github.com/lxn/win"
)

// Gather windows brings the windows on the Work PC's other monitors to the
// one being viewed. Match resolution gives each Work PC monitor shown full
// screen the resolution of the local monitor showing it, while in control.

// viewedDisplay is the Work PC monitor being viewed: in full screen the one
// under the pointer, in split windows the main window's, else the one chosen
// in Display. It is "" when one picture shows several monitors.
func (v *screenViewer) viewedDisplay() string {
	displays := v.workDisplays()
	id := v.sharedDisplay()
	switch {
	case v.mapped && len(v.views) > 0:
		var cursor win.POINT
		win.GetCursorPos(&cursor)
		id = v.views[0].displayID
		for _, view := range v.views {
			var rect win.RECT
			if win.GetWindowRect(view.mw.Handle(), &rect) && cursor.X >= rect.Left && cursor.X < rect.Right && cursor.Y >= rect.Top && cursor.Y < rect.Bottom {
				id = view.displayID
			}
		}
	case v.split && v.mainDisplay != "":
		id = v.mainDisplay
	}
	for _, display := range displays {
		if strings.EqualFold(display.ID, id) {
			return display.ID
		}
	}
	return ""
}

// gatherWindows is the Gather windows button; with every monitor in one
// picture it asks which one to gather them on.
func (v *screenViewer) gatherWindows(anchor *uikit.IconButton) {
	client := v.liveClient()
	if client == nil || !v.controlling.Load() || !client.HasCapability(screenview.CapabilityGatherWindows) {
		return
	}
	displays := v.workDisplays()
	id := v.viewedDisplay()
	if id == "" {
		if id = v.chooseDisplayMenu(anchor, displays); id == "" {
			return
		}
	}
	name := id
	for _, display := range displays {
		if display.ID == id {
			name = display.Name
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		result, err := client.GatherWindows(ctx, id)
		text := gatherText(result, name)
		if err != nil {
			text = "Could not gather the windows: " + err.Error()
		}
		v.setStatus(text)
		v.showBarNotice(text, barNoticeLinger)
	}()
}

// gatherText says how gathering windows went.
func gatherText(result screenview.GatherResult, display string) string {
	count := func(n int) string {
		if n == 1 {
			return "1 window"
		}
		return fmt.Sprintf("%d windows", n)
	}
	switch {
	case result.Moved == 0 && result.Failed == 0:
		return "Every window is already on " + display + "."
	case result.Failed == 0:
		return "Moved " + count(result.Moved) + " to " + display + "."
	case result.Moved == 0:
		return "Could not move " + count(result.Failed) + " to " + display + "."
	}
	return "Moved " + count(result.Moved) + " to " + display + "; " + count(result.Failed) + " did not move."
}

// chooseDisplayMenu asks for one of the Work PC's monitors below anchor.
func (v *screenViewer) chooseDisplayMenu(anchor *uikit.IconButton, displays []screenview.Display) string {
	menu := win.CreatePopupMenu()
	if menu == 0 || anchor == nil {
		return ""
	}
	defer procDestroyMenu.Call(uintptr(menu))
	for index, display := range displays {
		label, _ := syscall.UTF16PtrFromString("Gather on " + screenview.DisplayLabelWithSize(display))
		procAppendMenuW.Call(uintptr(menu), mfString, uintptr(index+1), uintptr(unsafe.Pointer(label)))
	}
	var rect win.RECT
	win.GetWindowRect(anchor.Handle(), &rect)
	owner := win.GetAncestor(anchor.Handle(), win.GA_ROOT)
	choice, _, _ := procTrackPopupMenu.Call(uintptr(menu), tpmReturnCmd|tpmTopAlign, uintptr(rect.Left), uintptr(rect.Bottom), 0, uintptr(owner), 0)
	if choice == 0 || int(choice) > len(displays) {
		return ""
	}
	return displays[choice-1].ID
}

// matchSettle lets quick changes, such as leaving and entering full screen
// for a new Monitors choice, end in one resolution change.
const matchSettle = 200 * time.Millisecond

// viewerMatch keeps the Work PC's resolutions in step with full screen.
type viewerMatch struct {
	mu sync.Mutex
	// wanted are the resolutions full screen asks for; none outside it.
	wanted []screenview.DisplayTarget
	// applied and client are what the Work PC was last asked for, and in
	// which session; the Work PC forgets it when control ends, which
	// generation counts.
	applied    string
	client     *screenview.LiveClient
	generation int
	// sending orders the requests.
	sending sync.Mutex
}

// matchTargets pairs each Work PC monitor shown full screen with the size of
// the local monitor showing it. A local monitor showing several is left out,
// and the first one showing a monitor decides.
func matchTargets(locals, remotes []screenview.Display, assignments []fullscreenAssignment) []screenview.DisplayTarget {
	var targets []screenview.DisplayTarget
	taken := map[string]bool{}
	for index, assignment := range assignments {
		id := assignment.Remote
		if strings.EqualFold(id, screenview.DisplayAll) && len(remotes) == 1 {
			id = remotes[0].ID
		}
		for _, remote := range remotes {
			if strings.EqualFold(remote.ID, id) && !taken[remote.ID] && index < len(locals) {
				taken[remote.ID] = true
				targets = append(targets, screenview.DisplayTarget{Display: remote.ID, Width: locals[index].Width, Height: locals[index].Height})
			}
		}
	}
	return targets
}

func (v *screenViewer) matchResolutionOn() bool {
	toggles := loadViewerToggles(v.cfg.SelectedDestination)
	return toggles.on(toggles.MatchResolution, false)
}

// setMatch changes the resolutions full screen asks for.
func (v *screenViewer) setMatch(targets []screenview.DisplayTarget) {
	v.match.mu.Lock()
	v.match.wanted = targets
	v.match.mu.Unlock()
	v.syncMatch()
}

// forgetMatch notes that the Work PC gave its monitors their own resolutions
// back, as it does when control ends.
func (v *screenViewer) forgetMatch() {
	v.match.mu.Lock()
	v.match.applied, v.match.client = "", nil
	v.match.generation++
	v.match.mu.Unlock()
}

// syncMatch asks the Work PC for the wanted resolutions if it has others.
func (v *screenViewer) syncMatch() {
	go func() {
		time.Sleep(matchSettle)
		v.match.sending.Lock()
		defer v.match.sending.Unlock()
		client := v.liveClient()
		v.match.mu.Lock()
		wanted, applied, generation := v.match.wanted, v.match.applied, v.match.generation
		if v.match.client != client {
			applied = ""
		}
		v.match.mu.Unlock()
		key := ""
		if len(wanted) > 0 {
			key = fmt.Sprint(wanted)
		}
		if client == nil || key == applied {
			return
		}
		note := func(text string) {
			v.setStatus(text)
			v.showBarNotice(text, barNoticeLinger)
		}
		if !client.HasCapability(screenview.CapabilityMatchDisplays) {
			note("The Work PC's resolution cannot be matched: it needs a current DeskFerry with remote control allowed.")
			return
		}
		if !v.controlling.Load() {
			if key != "" {
				note("The Work PC's resolution matches this PC's once you take control.")
			}
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		matches, err := client.MatchDisplays(ctx, wanted)
		if err != nil {
			if ctx.Err() == nil && v.liveClient() == client {
				note("Could not match the Work PC's resolution: " + err.Error())
			}
			return
		}
		v.match.mu.Lock()
		if v.match.generation == generation {
			v.match.applied, v.match.client = key, client
		}
		v.match.mu.Unlock()
		if text := matchText(wanted, matches, v.workDisplays()); text != "" {
			note(text)
		}
	}()
}

// matchText says which monitors did not take the resolution asked for, or
// that all did; it is empty when nothing was asked for.
func matchText(wanted []screenview.DisplayTarget, matches []screenview.DisplayMatch, displays []screenview.Display) string {
	if len(wanted) == 0 {
		return ""
	}
	var parts []string
	for index, match := range matches {
		if index >= len(wanted) {
			break
		}
		name := match.Display
		for _, display := range displays {
			if strings.EqualFold(display.ID, match.Display) {
				name = display.Name
			}
		}
		asked := fmt.Sprintf("%d×%d", wanted[index].Width, wanted[index].Height)
		switch match.Match {
		case screenview.MatchExact:
		case screenview.MatchSameShape:
			parts = append(parts, fmt.Sprintf("%s does not offer %s and uses %d×%d.", name, asked, match.Width, match.Height))
		case screenview.MatchNone:
			parts = append(parts, fmt.Sprintf("%s offers no resolution like %s and stays at %d×%d.", name, asked, match.Width, match.Height))
		default:
			parts = append(parts, fmt.Sprintf("%s could not change to %s: %s.", name, asked, match.Error))
		}
	}
	if len(parts) == 0 {
		return "The Work PC's resolution matches this PC's."
	}
	return strings.Join(parts, " ")
}
