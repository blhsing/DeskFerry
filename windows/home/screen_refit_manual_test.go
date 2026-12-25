//go:build windows

package homewindows

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"deskferry/internal/screenview"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// TestManualRefitFullscreen shows a destination's main monitor full screen on
// this PC's second monitor, disconnects that monitor for a few seconds as
// Windows + P's "PC screen only" does, and checks that the picture and the
// floating bar move to the remaining monitor and back. It first checks
// Ctrl+Alt+Shift+F through the keyboard hook. Set
// DESKFERRY_MANUAL_REFIT_DESTINATION to a destination; it sends no input.
func TestManualRefitFullscreen(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_REFIT_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_REFIT_DESTINATION")
	}
	runtime.LockOSThread()
	user32 := windows.NewLazySystemDLL("user32.dll")
	user32.NewProc("SetProcessDpiAwarenessContext").Call(^uintptr(3))
	activateAppManifest(t)
	topology := func(kind uintptr) uintptr {
		const apply = 0x80
		result, _, _ := user32.NewProc("SetDisplayConfig").Call(0, 0, 0, 0, apply|kind)
		return result
	}
	const pcScreenOnly, extend = 1, 4
	before := screenview.LocalDisplays()
	if len(before) != 2 {
		t.Skip("needs two monitors")
	}
	second := before[1]
	reconnect := func() {
		if len(screenview.LocalDisplays()) < 2 {
			topology(extend)
		}
	}
	defer reconnect()
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := selectDestinationConfig(&cfg, name); err != nil {
		t.Fatal(err)
	}
	toggles, display := loadViewerSettings().Toggles[strings.ToLower(name)], loadViewerDisplay(name)
	defer func() {
		_ = saveViewerToggle(name, func(t *viewerToggles) { *t = toggles })
		_ = saveViewerDisplay(name, display)
	}()
	_ = saveViewerToggle(name, func(t *viewerToggles) {
		*t = viewerToggles{Control: boolOf(false), Sound: boolOf(false), ClipboardSync: boolOf(false)}
	})
	_ = saveViewerDisplay(name, before[0].ID)
	viewer := &screenViewer{owner: &clientApp{cfg: cfg}, cfg: cfg, inputs: make(chan screenview.InputEvent, 2048)}
	if err := viewer.createWindow("DeskFerry refit test"); err != nil {
		t.Fatal(err)
	}
	win.SetWindowPos(viewer.mw.Handle(), 0, int32(second.X+100), int32(second.Y+100), 1200, 700, win.SWP_NOZORDER)
	viewer.mw.Show()
	var problems []string
	onUI := func(fn func()) {
		done := make(chan struct{})
		viewer.mw.Synchronize(func() { defer close(done); fn() })
		<-done
	}
	waitFor := func(what string, ok func() bool) {
		started := time.Now()
		for time.Since(started) < 5*time.Second {
			good := false
			onUI(func() { good = ok() })
			if good {
				t.Logf("%s after %s", what, time.Since(started).Round(100*time.Millisecond))
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		onUI(func() {
			t.Logf("mapped=%t views=%d bar=%t monitors=%v", viewer.mapped, len(viewer.views), viewer.bar != nil, screenview.LocalDisplays())
			if viewer.bar != nil && len(viewer.views) > 0 {
				t.Logf("picture %v bar %v", windowRectOf(viewer.views[0].mw.Handle()), windowRectOf(viewer.bar.mw.Handle()))
			}
		})
		problems = append(problems, "never: "+what)
	}
	on := func(monitor screenview.Display) func() bool {
		return func() bool {
			if !viewer.mapped || len(viewer.views) != 1 || viewer.bar == nil {
				return false
			}
			bar, picture := windowRectOf(viewer.bar.mw.Handle()), windowRectOf(viewer.views[0].mw.Handle())
			centred := bar.Min.X+bar.Dx()/2-(monitor.X+monitor.Width/2) < 3
			return picture == monitor.Rect() && bar.In(monitor.Rect()) && centred && bar.Min.Y < monitor.Y+40 && win.IsWindowVisible(viewer.bar.mw.Handle())
		}
	}
	go func() {
		defer viewer.mw.Synchronize(func() { viewer.mw.Close() })
		press := func() {
			viewer.controlling.Store(true)
			activeHookViewer.Store(viewer)
			viewer.focusCanvas()
			for _, key := range []uint32{0xA2, 0xA4, 0xA0, 'F'} {
				event := kbdLLHookStruct{VKCode: key}
				screenKeyboardHook(0, win.WM_KEYDOWN, uintptr(unsafe.Pointer(&event)))
			}
			hookModifiers.ctrl, hookModifiers.alt, hookModifiers.shift = false, false, false
			viewer.controlling.Store(false)
			activeHookViewer.CompareAndSwap(viewer, nil)
		}
		onUI(press)
		waitFor("the shortcut started full screen in control", func() bool { return viewer.mapped })
		onUI(press)
		waitFor("the shortcut ended it", func() bool { return !viewer.mapped })
		onUI(viewer.start)
		waitFor("connected", func() bool { return len(viewer.workDisplays()) == 2 })
		time.Sleep(300 * time.Millisecond)
		onUI(viewer.enterFullscreen)
		waitFor("full screen on the second monitor", on(second))
		if code := topology(pcScreenOnly); code != 0 {
			problems = append(problems, "could not disconnect the monitor")
			return
		}
		waitFor("the monitor is gone", func() bool { return len(screenview.LocalDisplays()) == 1 })
		waitFor("full screen and its bar on the remaining monitor", on(before[0]))
		time.Sleep(2500 * time.Millisecond) // the second look must change nothing
		waitFor("still there", on(before[0]))
		onUI(func() {
			hwnd := viewer.bar.mw.Handle()
			win.SetWindowPos(hwnd, 0, -900, 500, 0, 0, win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOACTIVATE)
			viewer.keepBarOnScreen()
			if bar := windowRectOf(hwnd); !bar.In(before[0].Rect()) {
				problems = append(problems, "a bar left outside did not come back")
			}
		})
		reconnect()
		waitFor("the monitor is back", func() bool { return len(screenview.LocalDisplays()) == 2 })
		waitFor("full screen and its bar back on it", on(second))
		onUI(viewer.exitFullscreen)
		onUI(viewer.stop)
	}()
	viewer.mw.Run()
	for _, problem := range problems {
		t.Error(problem)
	}
	if after := screenview.LocalDisplays(); len(after) != 2 || after[1].Rect() != second.Rect() {
		t.Errorf("monitors are %v, were %v", after, before)
	}
}
