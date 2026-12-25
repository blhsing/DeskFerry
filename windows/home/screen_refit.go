//go:build windows

package homewindows

import (
	"image"
	"strings"
	"syscall"
	"time"

	"deskferry/internal/screenview"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// Full screen follows this PC's monitors: when one is switched off, plugged
// in or changes its resolution, the pictures move to monitors that are there
// and the floating bar with them. Before, both stayed where they were when
// full screen began, and a monitor that went to sleep overnight took the bar
// with it.

const (
	wmDisplayChange = 0x007E
	// A monitor change comes as several messages, and Windows moves windows
	// around itself for a moment after; look once it is quiet, and again
	// later for what it moved since.
	refitSettle = 700 * time.Millisecond
	refitAgain  = 3 * time.Second
)

var (
	comctl32Refit         = windows.NewLazySystemDLL("comctl32.dll")
	procSubclassRefit     = comctl32Refit.NewProc("SetWindowSubclass")
	procDefSubclassRefit  = comctl32Refit.NewProc("DefSubclassProc")
	displayChangeCallback = syscall.NewCallback(displayChangeProc)
	// displayChangeViewers are the open viewers by window; UI thread only.
	displayChangeViewers = map[win.HWND]*screenViewer{}
)

const displayChangeSubclassID = uintptr(0x44464443) // "DFDC"

// followDisplayChanges refits full screen whenever this PC's monitors change.
// The main window gets the message even while full screen hides it.
func (v *screenViewer) followDisplayChanges() {
	hwnd := v.mw.Handle()
	displayChangeViewers[hwnd] = v
	v.mw.Disposing().Attach(func() { delete(displayChangeViewers, hwnd) })
	procSubclassRefit.Call(uintptr(hwnd), displayChangeCallback, displayChangeSubclassID, 0)
}

func displayChangeProc(hwnd win.HWND, msg uint32, wParam, lParam, _, _ uintptr) uintptr {
	if msg == wmDisplayChange {
		if v := displayChangeViewers[hwnd]; v != nil && v.mapped {
			v.refitSoon()
		}
	}
	result, _, _ := procDefSubclassRefit.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return result
}

func (v *screenViewer) refitSoon() {
	for _, timer := range v.refitTimers {
		timer.Stop()
	}
	v.refitTimers = []*time.Timer{
		time.AfterFunc(refitSettle, func() { v.onUI(v.refitFullscreen) }),
		time.AfterFunc(refitAgain, func() { v.onUI(v.refitFullscreen) }),
	}
}

// fullscreenPlace is a picture of full screen: what it shows, and the local
// monitor it was put on when full screen began.
type fullscreenPlace struct {
	local  screenview.Display
	remote string
}

// placeFullscreen assigns the pictures of full screen to the monitors there
// are now: each to its own monitor, known by its ID or, since Windows may
// number monitors anew, by its place and size. When none of those is left,
// the first picture goes to the main monitor, so something always shows.
func placeFullscreen(locals []screenview.Display, wanted []fullscreenPlace) []fullscreenAssignment {
	result := make([]fullscreenAssignment, len(locals))
	for index, local := range locals {
		result[index].Local = local.ID
	}
	placed := make([]bool, len(wanted))
	claim := func(same func(a, b screenview.Display) bool) {
		for number, place := range wanted {
			for index, local := range locals {
				if !placed[number] && result[index].Remote == "" && same(local, place.local) {
					result[index].Remote = place.remote
					placed[number] = true
				}
			}
		}
	}
	claim(func(a, b screenview.Display) bool { return strings.EqualFold(a.ID, b.ID) })
	claim(func(a, b screenview.Display) bool { return a.Rect() == b.Rect() })
	for _, ok := range placed {
		if ok {
			return result
		}
	}
	if len(locals) > 0 && len(wanted) > 0 {
		result[0].Remote = wanted[0].remote
	}
	return result
}

// keepOnScreen moves a window's rectangle fully onto the monitor it overlaps
// most, or the nearest one when it is on none.
func keepOnScreen(window image.Rectangle, monitors []image.Rectangle) image.Rectangle {
	if len(monitors) == 0 {
		return window
	}
	best, bestArea, bestDistance := 0, -1, 0
	for index, monitor := range monitors {
		overlap := window.Intersect(monitor)
		area := overlap.Dx() * overlap.Dy()
		dx := max(monitor.Min.X-window.Max.X, window.Min.X-monitor.Max.X, 0)
		dy := max(monitor.Min.Y-window.Max.Y, window.Min.Y-monitor.Max.Y, 0)
		distance := dx*dx + dy*dy
		if area > bestArea || (area == bestArea && distance < bestDistance) {
			best, bestArea, bestDistance = index, area, distance
		}
	}
	monitor := monitors[best]
	x := max(monitor.Min.X, min(window.Min.X, monitor.Max.X-window.Dx()))
	y := max(monitor.Min.Y, min(window.Min.Y, monitor.Max.Y-window.Dy()))
	return image.Rect(x, y, x+window.Dx(), y+window.Dy())
}

func monitorRects(locals []screenview.Display) []image.Rectangle {
	rects := make([]image.Rectangle, len(locals))
	for index, local := range locals {
		rects[index] = local.Rect()
	}
	return rects
}

func windowRectOf(hwnd win.HWND) image.Rectangle {
	var rect win.RECT
	win.GetWindowRect(hwnd, &rect)
	return image.Rect(int(rect.Left), int(rect.Top), int(rect.Right), int(rect.Bottom))
}

// keepBarOnScreen brings the floating bar back onto a monitor.
func (v *screenViewer) keepBarOnScreen() {
	if v.bar == nil || v.bar.mw == nil {
		return
	}
	hwnd := v.bar.mw.Handle()
	now := windowRectOf(hwnd)
	if want := keepOnScreen(now, monitorRects(screenview.LocalDisplays())); want != now {
		win.SetWindowPos(hwnd, 0, int32(want.Min.X), int32(want.Min.Y), 0, 0, win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOACTIVATE)
	}
	v.placeBarNotice(v.bar)
}

// refitFullscreen puts full screen on the monitors there are now. It changes
// nothing when everything is already in place.
func (v *screenViewer) refitFullscreen() {
	if !v.mapped {
		return
	}
	locals := screenview.LocalDisplays()
	if len(locals) == 0 {
		return // every monitor is off; the next change brings one back
	}
	plan := placeFullscreen(locals, v.fullscreenPlaces)
	// Give the keyboard back only if full screen had it: the person may be
	// in another program, or at the lock screen.
	foreground := win.GetForegroundWindow()
	ours := v.bar != nil && v.bar.mw.Handle() == foreground
	free := map[string]*monitorView{}
	for _, view := range v.views {
		ours = ours || view.mw.Handle() == foreground
		free[view.displayID] = view
	}
	type placement struct {
		view   *monitorView
		remote string
		local  screenview.Display
	}
	var placements []placement
	for index, assignment := range plan {
		if assignment.Remote == "" {
			continue
		}
		view := free[assignment.Remote]
		delete(free, assignment.Remote)
		placements = append(placements, placement{view, assignment.Remote, locals[index]})
	}
	if len(placements) == 0 {
		return
	}
	first := placements[0]
	barMonitor := first.local.Rect()
	// The bar belongs to the first picture's window and closes with it, and
	// takes its place and size from its monitor: open it anew when either
	// changes. Windows may have moved the picture already, so its place says
	// nothing about the bar's.
	reopenBar := v.bar == nil || first.view == nil || first.view != v.views[0] || v.bar.monitor != barMonitor
	if reopenBar {
		v.closeBar()
	}
	var views []*monitorView
	for _, place := range placements {
		bounds := walk.Rectangle{X: place.local.X, Y: place.local.Y, Width: place.local.Width, Height: place.local.Height}
		view := place.view
		if view == nil {
			opened, err := v.openView(place.remote, v.mw.Title(), bounds, true)
			if err != nil {
				v.owner.appendLog("Could not open full screen on %s: %v.", place.local.Name, err)
				continue
			}
			view = opened
		} else if windowRectOf(view.mw.Handle()) != place.local.Rect() {
			// Twice: crossing to a monitor with another scaling resizes the
			// window once more.
			for range 2 {
				win.SetWindowPos(view.mw.Handle(), 0, int32(bounds.X), int32(bounds.Y), int32(bounds.Width), int32(bounds.Height), win.SWP_NOZORDER|win.SWP_NOACTIVATE)
			}
		}
		views = append(views, view)
	}
	for _, view := range free {
		view.close()
	}
	v.views = views
	if len(views) == 0 {
		v.exitFullscreen()
		return
	}
	if reopenBar {
		v.openBar(views[0])
		v.owner.appendLog("This PC's monitors changed; full screen now uses %s.", first.local.Name)
	} else {
		v.keepBarOnScreen()
	}
	if ours && reopenBar {
		win.SetForegroundWindow(views[0].mw.Handle())
		win.SetFocus(views[0].canvas.Handle())
	}
	v.invalidateViews()
	if v.matchResolutionOn() {
		v.setMatch(matchTargets(locals, v.workDisplays(), plan))
	}
}

// keepWindowOnScreen brings the viewer's window back onto a monitor when the
// one it was on is gone.
func (v *screenViewer) keepWindowOnScreen() {
	hwnd := v.mw.Handle()
	monitors := monitorRects(screenview.LocalDisplays())
	now := windowRectOf(hwnd)
	for _, monitor := range monitors {
		if overlap := now.Intersect(monitor); overlap.Dx() >= 100 && overlap.Dy() >= 40 {
			return
		}
	}
	maximized := win.IsZoomed(hwnd)
	if maximized {
		win.ShowWindow(hwnd, win.SW_RESTORE)
		now = windowRectOf(hwnd)
	}
	want := keepOnScreen(now, monitors)
	win.SetWindowPos(hwnd, 0, int32(want.Min.X), int32(want.Min.Y), 0, 0, win.SWP_NOSIZE|win.SWP_NOZORDER)
	if maximized {
		win.ShowWindow(hwnd, win.SW_MAXIMIZE)
	}
}

// isFullscreenShortcut reports Ctrl+Alt+Shift+F on a canvas that has the
// keyboard while the viewer is not in control; the keyboard hook sees it
// while it is.
func isFullscreenShortcut(msg uint32, wParam uintptr) bool {
	down := func(key int32) bool { return win.GetKeyState(key) < 0 }
	return (msg == win.WM_KEYDOWN || msg == win.WM_SYSKEYDOWN) && wParam == 'F' && down(win.VK_CONTROL) && down(win.VK_MENU) && down(win.VK_SHIFT)
}
