//go:build windows

package homewindows

import (
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"

	"deskferry/internal/screenview"
)

// TestManualViewerStaysMaximizedAcrossMainMinimize opens a main window and a
// maximized viewer, minimizes and restores the main window as a taskbar click
// does, and checks that the viewer stays maximized throughout. Set
// DESKFERRY_MANUAL_RESTORE=1 to run it.
func TestManualViewerStaysMaximizedAcrossMainMinimize(t *testing.T) {
	if os.Getenv("DESKFERRY_MANUAL_RESTORE") == "" {
		t.Skip("set DESKFERRY_MANUAL_RESTORE=1 to open windows on this PC")
	}
	runtime.LockOSThread()
	activateAppManifest(t)
	var main *walk.MainWindow
	if err := (MainWindow{AssignTo: &main, Title: "DeskFerry restore test", Size: Size{Width: 600, Height: 400}, Layout: VBox{}}).Create(); err != nil {
		t.Fatal(err)
	}
	main.Show()
	viewer := &screenViewer{owner: &clientApp{mw: main}, inputs: make(chan screenview.InputEvent, 16)}
	if err := viewer.createWindow("DeskFerry viewer restore test"); err != nil {
		t.Fatal(err)
	}
	viewer.mw.Show()
	win.ShowWindow(viewer.mw.Handle(), win.SW_MAXIMIZE)
	var failures []string
	check := func(label string) {
		zoomed, visible := win.IsZoomed(viewer.mw.Handle()), win.IsWindowVisible(viewer.mw.Handle())
		t.Logf("%s: viewer zoomed=%t visible=%t; main iconic=%t", label, zoomed, visible, win.IsIconic(main.Handle()))
		if !zoomed || !visible {
			failures = append(failures, label)
		}
	}
	go func() {
		time.Sleep(1500 * time.Millisecond)
		main.Synchronize(func() { check("before") })
		win.PostMessage(main.Handle(), win.WM_SYSCOMMAND, win.SC_MINIMIZE, 0)
		time.Sleep(1500 * time.Millisecond)
		main.Synchronize(func() {
			if !win.IsIconic(main.Handle()) {
				failures = append(failures, "the main window did not minimize")
			}
			check("main minimized")
		})
		win.PostMessage(main.Handle(), win.WM_SYSCOMMAND, win.SC_RESTORE, 0)
		time.Sleep(1500 * time.Millisecond)
		main.Synchronize(func() {
			check("main restored")
			viewer.mw.Dispose()
			main.Close()
		})
	}()
	main.Run()
	if len(failures) > 0 {
		t.Fatalf("the viewer was not maximized and visible at: %v", failures)
	}
}
