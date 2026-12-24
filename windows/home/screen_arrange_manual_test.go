//go:build windows

package homewindows

import (
	"image/png"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"deskferry/internal/screenview"

	"golang.org/x/sys/windows"
)

// TestManualMatchInFullscreen goes full screen on a destination in control,
// asks its last monitor for DESKFERRY_MANUAL_ARRANGE_SIZE (such as
// 1680x1050) and checks that the picture follows, that releasing control and
// leaving full screen give the monitor its own resolution back. Set
// DESKFERRY_MANUAL_ARRANGE_DESTINATION to a destination; it sends no input.
// DESKFERRY_MANUAL_ARRANGE_SHOT saves a picture of the floating bar.
func TestManualMatchInFullscreen(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_ARRANGE_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_ARRANGE_DESTINATION")
	}
	width, height := 1680, 1050
	runtime.LockOSThread()
	windows.NewLazySystemDLL("user32.dll").NewProc("SetProcessDpiAwarenessContext").Call(^uintptr(3))
	activateAppManifest(t)
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := selectDestinationConfig(&cfg, name); err != nil {
		t.Fatal(err)
	}
	before := loadViewerSettings().Toggles[strings.ToLower(name)]
	defer func() { _ = saveViewerToggle(name, func(t *viewerToggles) { *t = before }) }()
	_ = saveViewerToggle(name, func(t *viewerToggles) {
		*t = viewerToggles{Control: boolOf(true), Sound: boolOf(false), ClipboardSync: boolOf(false), MatchResolution: boolOf(true)}
	})
	viewer := &screenViewer{owner: &clientApp{cfg: cfg}, cfg: cfg, inputs: make(chan screenview.InputEvent, 2048)}
	if err := viewer.createWindow("DeskFerry match test"); err != nil {
		t.Fatal(err)
	}
	viewer.mw.Show()
	viewer.start()
	var problems []string
	onUI := func(fn func()) {
		done := make(chan struct{})
		viewer.mw.Synchronize(func() { defer close(done); fn() })
		<-done
	}
	size := func(id string) (int, int) {
		for _, display := range viewer.workDisplays() {
			if display.ID == id {
				return display.Width, display.Height
			}
		}
		return 0, 0
	}
	waitFor := func(what string, ok func() bool) bool {
		started := time.Now()
		for time.Since(started) < 8*time.Second {
			if ok() {
				t.Logf("%s after %s", what, time.Since(started).Round(100*time.Millisecond))
				return true
			}
			time.Sleep(100 * time.Millisecond)
		}
		problems = append(problems, "never: "+what)
		return false
	}
	go func() {
		defer viewer.mw.Synchronize(func() { viewer.mw.Close() })
		if !waitFor("in control", func() bool { return viewer.controlling.Load() && len(viewer.workDisplays()) > 0 }) {
			return
		}
		displays := viewer.workDisplays()
		last := displays[len(displays)-1]
		has := func(w, h int) func() bool {
			return func() bool { a, b := size(last.ID); return a == w && b == h }
		}
		onUI(viewer.enterFullscreen)
		time.Sleep(600 * time.Millisecond)
		viewer.setMatch([]screenview.DisplayTarget{{Display: last.ID, Width: width, Height: height}})
		waitFor("the monitor matched", has(width, height))
		time.Sleep(500 * time.Millisecond)
		onUI(func() {
			rect := viewer.displayRect(last.ID)
			t.Logf("full screen shows %v of the frame; gather goes to %q; notice %q", rect, viewer.viewedDisplay(), viewer.bar.notice.label.Text())
			if rect.Dx() != width || rect.Dy() != height {
				problems = append(problems, "the full-screen picture did not follow the new size")
			}
			if !viewer.bar.gather.Enabled() {
				problems = append(problems, "Gather windows is not available in control")
			}
			if path := os.Getenv("DESKFERRY_MANUAL_ARRANGE_SHOT"); path != "" {
				if picture := printWindowTop(viewer.bar.mw.Handle(), 60); picture != nil {
					if file, err := os.Create(path); err == nil {
						_ = png.Encode(file, picture)
						_ = file.Close()
					}
				}
			}
		})
		viewer.setControlling(false)
		waitFor("restored with control released", has(last.Width, last.Height))
		time.Sleep(300 * time.Millisecond)
		viewer.setControlling(true)
		waitFor("matched again with control", has(width, height))
		onUI(viewer.exitFullscreen)
		waitFor("restored on leaving full screen", has(last.Width, last.Height))
		onUI(viewer.stop)
	}()
	viewer.mw.Run()
	for _, problem := range problems {
		t.Error(problem)
	}
}
