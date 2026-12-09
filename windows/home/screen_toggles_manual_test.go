//go:build windows

package homewindows

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"deskferry/internal/screenview"

	"golang.org/x/sys/windows"
)

// TestManualTogglesRestore saves full screen, sound off and control for a
// destination, opens a viewer and checks they come back, then puts the
// destination's toggles back as they were. Set
// DESKFERRY_MANUAL_TOGGLES_DESTINATION to a destination; it opens a live
// session for about fifteen seconds and takes control without sending input.
func TestManualTogglesRestore(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_TOGGLES_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_TOGGLES_DESTINATION")
	}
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
	defer func() {
		_ = saveViewerToggle(name, func(t *viewerToggles) { *t = before })
	}()
	if err := saveViewerToggle(name, func(t *viewerToggles) {
		t.Fullscreen, t.Split, t.Sound, t.Control = boolOf(true), boolOf(false), boolOf(false), boolOf(true)
		t.Privacy, t.Microphone = boolOf(false), boolOf(false)
	}); err != nil {
		t.Fatal(err)
	}
	viewer := &screenViewer{owner: &clientApp{cfg: cfg}, cfg: cfg, inputs: make(chan screenview.InputEvent, 2048)}
	if err := viewer.createWindow("DeskFerry toggles test"); err != nil {
		t.Fatal(err)
	}
	viewer.mw.Show()
	viewer.start()
	var problems []string
	check := func(what string, ok bool) {
		t.Logf("%s: %v", what, ok)
		if !ok {
			problems = append(problems, what)
		}
	}
	go func() {
		defer viewer.mw.Synchronize(func() { viewer.mw.Close() })
		time.Sleep(10 * time.Second)
		viewer.mw.Synchronize(func() {
			check("full screen restored", viewer.mapped)
			check("sound stayed off", !viewer.soundOn())
			check("control restored", viewer.controlling.Load())
			// Your own click is remembered.
			viewer.toggleControl()
			check("released control is saved", !loadViewerToggles(name).on(loadViewerToggles(name).Control, true))
			viewer.toggleFullscreen()
			check("leaving full screen is saved", !loadViewerToggles(name).on(loadViewerToggles(name).Fullscreen, true))
			viewer.stop()
		})
		time.Sleep(time.Second)
	}()
	viewer.mw.Run()
	for _, problem := range problems {
		t.Error("not as expected: " + problem)
	}
}
