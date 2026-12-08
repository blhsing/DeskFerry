//go:build windows

package homewindows

import (
	"image/png"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"deskferry/internal/screenview"
)

// TestManualSplitAndFullscreen opens the viewer for a destination with
// several monitors, splits it into monitor windows, then goes full screen
// across this PC's monitors with the floating bar, saving a screenshot of
// this PC after each step in DESKFERRY_MANUAL_MONITORS_DIR. It drags the
// floating bar with this PC's real mouse, then shows one Work PC monitor full
// screen on the monitor the window is on. Set
// DESKFERRY_MANUAL_MONITORS_DESTINATION to a destination.
func TestManualSplitAndFullscreen(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_MONITORS_DESTINATION")
	dir := os.Getenv("DESKFERRY_MANUAL_MONITORS_DIR")
	if name == "" || dir == "" {
		t.Skip("set DESKFERRY_MANUAL_MONITORS_DESTINATION and DESKFERRY_MANUAL_MONITORS_DIR")
	}
	runtime.LockOSThread()
	activateAppManifest(t)
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := selectDestinationConfig(&cfg, name); err != nil {
		t.Fatal(err)
	}
	viewer := &screenViewer{owner: &clientApp{cfg: cfg}, cfg: cfg, inputs: make(chan screenview.InputEvent, 2048)}
	if err := viewer.createWindow("DeskFerry monitors test"); err != nil {
		t.Fatal(err)
	}
	viewer.mw.Show()
	viewer.start()
	shot := func(name string) {
		if image, err := screenview.CaptureDesktop(); err == nil {
			if file, err := os.Create(filepath.Join(dir, name)); err == nil {
				_ = png.Encode(file, image)
				_ = file.Close()
			}
		}
	}
	describe := func(step string) {
		t.Logf("%s: split=%t mapped=%t main source=%v views=%d bar=%t status=%q", step, viewer.split, viewer.mapped, viewer.mainSource(), len(viewer.views), viewer.bar != nil, viewer.status.Text())
		for _, view := range viewer.views {
			source, dst := view.mapping()
			t.Logf("  view %s at %v shows %v in %v", view.displayID, view.mw.BoundsPixels(), source, dst)
		}
		if viewer.bar != nil {
			t.Logf("  bar at %v", viewer.bar.mw.BoundsPixels())
		}
	}
	var chosen, chosenBefore string
	steps := []struct {
		after time.Duration
		do    func()
	}{
		{6 * time.Second, func() { describe("start"); viewer.setSplit(true) }},
		{4 * time.Second, func() { describe("split"); shot("1-split.png"); viewer.setSplit(false) }},
		{2 * time.Second, func() { describe("unsplit"); viewer.enterFullscreen() }},
		{4 * time.Second, func() { describe("full screen"); shot("2-fullscreen.png") }},
		{100 * time.Millisecond, func() { dragBar(t, viewer) }},
		{2 * time.Second, func() { describe("bar dragged"); viewer.exitFullscreen() }},
		{2 * time.Second, func() {
			describe("after")
			// One monitor chosen in Display fills the monitor the window is on.
			remotes := viewer.workDisplays()
			locals := screenview.LocalDisplays()
			if len(remotes) < 2 || len(locals) < 2 {
				t.Log("single-display full screen needs two monitors on each PC")
				return
			}
			chosenBefore = loadViewerDisplay(viewer.cfg.SelectedDestination)
			chosen = remotes[1].ID
			_ = saveViewerDisplay(viewer.cfg.SelectedDestination, chosen)
			go viewer.sendDisplay(viewer.liveClient(), chosen)
			last := locals[len(locals)-1]
			_ = viewer.mw.SetBoundsPixels(walk.Rectangle{X: last.X + 100, Y: last.Y + 100, Width: 900, Height: 600})
		}},
		{3 * time.Second, func() {
			if chosen == "" {
				return
			}
			viewer.enterFullscreen()
		}},
		{3 * time.Second, func() {
			if chosen == "" {
				return
			}
			describe("single display")
			shot("3-single.png")
			last := screenview.LocalDisplays()[len(screenview.LocalDisplays())-1]
			if len(viewer.views) != 1 || viewer.views[0].displayID != chosen || viewer.views[0].mw.BoundsPixels().X != last.X {
				t.Errorf("single-display full screen should show %s alone on %s", chosen, last.Name)
			}
			viewer.exitFullscreen()
			_ = saveViewerDisplay(viewer.cfg.SelectedDestination, chosenBefore)
		}},
		{2 * time.Second, func() { checkDisplayListStaysOpen(t, viewer) }},
		{4 * time.Second, func() {
			win.SendMessage(viewer.displayBox.Handle(), cbShowDropDown, 0, 0)
			checkMonitorDialog(t, viewer)
		}},
		{2 * time.Second, func() { viewer.mw.Close() }},
	}
	var at time.Duration
	for _, step := range steps {
		at += step.after
		do := step.do
		time.AfterFunc(at, func() { viewer.mw.Synchronize(do) })
	}
	viewer.mw.Run()
}

// dragBar drags the floating bar's grip 200 pixels to the right with the
// real mouse, as a person would, and logs where the bar went.
func dragBar(t *testing.T, viewer *screenViewer) {
	if viewer.bar == nil {
		t.Error("no floating bar")
		return
	}
	before := viewer.bar.mw.BoundsPixels()
	x, y := int32(before.X+14), int32(before.Y+before.Height/2)
	win.SetCursorPos(x, y)
	click := func(flags uint32) {
		input := win.MOUSE_INPUT{Type: win.INPUT_MOUSE, Mi: win.MOUSEINPUT{DwFlags: flags}}
		win.SendInput(1, unsafe.Pointer(&input), int32(unsafe.Sizeof(input)))
	}
	go func() {
		// The UI thread must be free to answer WM_SETCURSOR.
		win.SetCursorPos(x, y)
		time.Sleep(200 * time.Millisecond)
		var at win.POINT
		if win.GetCursorPos(&at); at.X != x || at.Y != y {
			t.Logf("other input moved the pointer to (%d,%d); the drag is not checked", at.X, at.Y)
			return
		}
		type cursorInfo struct {
			Size, Flags uint32
			Cursor      win.HCURSOR
			X, Y        int32
		}
		info := cursorInfo{Size: uint32(unsafe.Sizeof(cursorInfo{}))}
		windows.NewLazySystemDLL("user32.dll").NewProc("GetCursorInfo").Call(uintptr(unsafe.Pointer(&info)))
		if sizeAll := win.LoadCursor(0, win.MAKEINTRESOURCE(win.IDC_SIZEALL)); info.Cursor != sizeAll {
			t.Errorf("cursor over the grip is %#x, not the move cursor %#x", info.Cursor, sizeAll)
		}
		click(win.MOUSEEVENTF_LEFTDOWN)
		for step := int32(1); step <= 20; step++ {
			time.Sleep(15 * time.Millisecond)
			win.SetCursorPos(x+step*10, y)
		}
		time.Sleep(50 * time.Millisecond)
		moved := false
		if win.GetCursorPos(&at); at.X != x+200 || at.Y != y {
			moved = true
		}
		click(win.MOUSEEVENTF_LEFTUP)
		time.Sleep(200 * time.Millisecond)
		viewer.mw.Synchronize(func() {
			after := viewer.bar.mw.BoundsPixels()
			t.Logf("bar dragged from %v to %v", before, after)
			if moved {
				t.Logf("other input moved the pointer during the drag; not checked")
			} else if after.X-before.X < 150 {
				t.Errorf("the bar did not follow the drag: %v -> %v", before, after)
			}
		})
	}()
}

const cbShowDropDown = 0x014F

// checkDisplayListStaysOpen opens the Display list; it must still be open
// after the session's once-a-second refreshes (closed by the next step).
func checkDisplayListStaysOpen(t *testing.T, viewer *screenViewer) {
	viewer.activateWindow()
	viewer.displayBox.SetFocus()
	win.SendMessage(viewer.displayBox.Handle(), cbShowDropDown, 1, 0)
	go func() {
		start := time.Now()
		for _, at := range []time.Duration{100 * time.Millisecond, 600 * time.Millisecond, 1600 * time.Millisecond, 3500 * time.Millisecond} {
			time.Sleep(at - time.Since(start))
			open := make(chan bool)
			viewer.mw.Synchronize(func() { open <- viewer.displayBox.SendMessage(cbGetDroppedState, 0, 0) != 0 })
			if !<-open {
				t.Errorf("the Display list closed on its own within %v", at)
				return
			}
		}
		t.Log("the Display list stayed open")
	}()
}

// checkMonitorDialog chooses the Work PC monitors in reverse in the Monitors
// dialog, checks they were saved and are shown again when it reopens, then
// puts the saved choices back.
func checkMonitorDialog(t *testing.T, viewer *screenViewer) {
	destination := viewer.cfg.SelectedDestination
	original := loadViewerMonitorMap(destination)
	defer func() {
		monitorDialogStarted = nil
		_ = saveViewerMonitorMap(destination, original)
	}()
	remotes := viewer.workDisplays()
	if len(remotes) < 2 {
		t.Log("the Monitors dialog check needs two Work PC monitors")
		return
	}
	// Choices are Nothing, All monitors, then the Work PC monitors.
	want := []int{3, 2}
	monitorDialogStarted = func(boxes []*walk.ComboBox, ok *walk.PushButton) {
		for index, box := range boxes {
			if index < len(want) {
				_ = box.SetCurrentIndex(want[index])
			}
		}
		win.PostMessage(ok.Handle(), win.BM_CLICK, 0, 0)
	}
	viewer.showMonitorDialog()
	saved := loadViewerMonitorMap(destination)
	t.Logf("saved monitor map: %+v", saved)
	if len(saved) < 2 || saved[0].Remote != remotes[1].ID || saved[1].Remote != remotes[0].ID {
		t.Errorf("the Monitors choices were not saved: %+v", saved)
	}
	var shown []int
	monitorDialogStarted = func(boxes []*walk.ComboBox, ok *walk.PushButton) {
		for _, box := range boxes {
			shown = append(shown, box.CurrentIndex())
		}
		win.PostMessage(ok.Handle(), win.BM_CLICK, 0, 0)
	}
	viewer.showMonitorDialog()
	if len(shown) < 2 || shown[0] != want[0] || shown[1] != want[1] {
		t.Errorf("the reopened dialog shows %v, want %v", shown, want)
	}
}
