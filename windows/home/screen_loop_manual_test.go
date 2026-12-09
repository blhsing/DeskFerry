//go:build windows

package homewindows

import (
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/lxn/walk"
	"golang.org/x/sys/windows"

	"deskferry/internal/screenview"
)

// TestManualViewerStaysOpen opens a viewer of a destination for a while, so
// two PCs can view each other. Set DESKFERRY_MANUAL_VIEW_DESTINATION, and
// optionally DESKFERRY_MANUAL_VIEW_SECONDS (default 60) and
// DESKFERRY_MANUAL_VIEW_SHOTS, a folder for screenshots of this PC taken
// every 10 seconds.
func TestManualViewerStaysOpen(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_VIEW_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_VIEW_DESTINATION")
	}
	seconds := 60
	if value, err := strconv.Atoi(os.Getenv("DESKFERRY_MANUAL_VIEW_SECONDS")); err == nil {
		seconds = value
	}
	runtime.LockOSThread()
	// Per-monitor DPI aware, as DeskFerry.exe is through its manifest.
	windows.NewLazySystemDLL("user32.dll").NewProc("SetProcessDpiAwarenessContext").Call(^uintptr(3))
	activateAppManifest(t)
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := selectDestinationConfig(&cfg, name); err != nil {
		t.Fatal(err)
	}
	viewer := &screenViewer{owner: &clientApp{cfg: cfg}, cfg: cfg, inputs: make(chan screenview.InputEvent, 2048)}
	if err := viewer.createWindow("DeskFerry loop test"); err != nil {
		t.Fatal(err)
	}
	_ = viewer.mw.SetBoundsPixels(walk.Rectangle{X: 80, Y: 80, Width: 1400, Height: 860})
	viewer.mw.Show()
	viewer.start()
	if dir := os.Getenv("DESKFERRY_MANUAL_VIEW_SHOTS"); dir != "" {
		for at := 10; at < seconds; at += 10 {
			step := at
			time.AfterFunc(time.Duration(at)*time.Second-time.Second, func() { viewer.mw.Synchronize(viewer.activateWindow) })
			time.AfterFunc(time.Duration(at)*time.Second, func() {
				if shot, err := screenview.CaptureDesktop(); err == nil {
					if file, err := os.Create(filepath.Join(dir, "loop-"+strconv.Itoa(step)+".png")); err == nil {
						_ = png.Encode(file, shot)
						_ = file.Close()
					}
				}
			})
		}
	}
	time.AfterFunc(time.Duration(seconds)*time.Second, func() { viewer.mw.Synchronize(func() { viewer.mw.Close() }) })
	viewer.mw.Run()
}
