//go:build windows

package homewindows

import (
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/lxn/win"

	"deskferry/internal/screenview"
)

// TestManualViewerLayoutFillsTheWindow maximizes a viewer, toggles full
// screen on and off, and checks after each step that the viewer's content
// fills exactly the window's client area. Set DESKFERRY_MANUAL_LAYOUT=1.
func TestManualViewerLayoutFillsTheWindow(t *testing.T) {
	if os.Getenv("DESKFERRY_MANUAL_LAYOUT") == "" {
		t.Skip("set DESKFERRY_MANUAL_LAYOUT=1 to open a viewer window on this PC")
	}
	runtime.LockOSThread()
	activateAppManifest(t)
	viewer := &screenViewer{owner: &clientApp{}, inputs: make(chan screenview.InputEvent, 16)}
	if err := viewer.createWindow("DeskFerry viewer layout test"); err != nil {
		t.Fatal(err)
	}
	viewer.mw.Show()
	win.ShowWindow(viewer.mw.Handle(), win.SW_MAXIMIZE)
	var failures []string
	check := func(label string) {
		var client win.RECT
		win.GetClientRect(viewer.mw.Handle(), &client)
		content := viewer.viewport.Parent().AsWindowBase().ClientBoundsPixels()
		status := viewer.status.Parent().AsWindowBase().BoundsPixels()
		t.Logf("%s: client %dx%d; content %dx%d; status bar bottom %d; fullscreen=%t zoomed=%t", label, client.Right, client.Bottom,
			content.Width, content.Height, status.Y+status.Height, viewer.mw.Fullscreen(), win.IsZoomed(viewer.mw.Handle()))
		if content.Width != int(client.Right) || content.Height != int(client.Bottom) {
			failures = append(failures, label)
		}
	}
	step := func(label string, action func()) {
		done := make(chan struct{})
		viewer.mw.Synchronize(func() { action(); close(done) })
		<-done
		time.Sleep(1200 * time.Millisecond)
		viewer.mw.Synchronize(func() { check(label) })
	}
	go func() {
		time.Sleep(1200 * time.Millisecond)
		viewer.mw.Synchronize(func() { check("maximized") })
		step("full screen", viewer.toggleFullscreen)
		step("full screen off", viewer.toggleFullscreen)
		step("restored", func() { win.ShowWindow(viewer.mw.Handle(), win.SW_RESTORE) })
		step("restored, full screen", viewer.toggleFullscreen)
		step("restored, full screen off", viewer.toggleFullscreen)
		time.Sleep(300 * time.Millisecond)
		viewer.mw.Synchronize(func() { viewer.mw.Close() })
	}()
	viewer.mw.Run()
	if len(failures) > 0 {
		t.Fatalf("the content did not fill the window at: %v", failures)
	}
}
