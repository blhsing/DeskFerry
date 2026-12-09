//go:build windows

package homewindows

import (
	"image"
	"image/png"
	"os"
	"runtime"
	"testing"
	"time"

	"deskferry/internal/screenview"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// TestManualBarNotice shows a clipboard transfer's progress below the
// full-screen bar, then how it ended, and checks the note hides itself. Set
// DESKFERRY_MANUAL_NOTICE_DESTINATION to a destination; it opens a live
// session in full screen for about ten seconds.
// DESKFERRY_MANUAL_NOTICE_SHOT saves the note as a PNG.
func TestManualBarNotice(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_NOTICE_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_NOTICE_DESTINATION")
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
	viewer := &screenViewer{owner: &clientApp{cfg: cfg}, cfg: cfg, inputs: make(chan screenview.InputEvent, 2048)}
	if err := viewer.createWindow("DeskFerry notice test"); err != nil {
		t.Fatal(err)
	}
	viewer.mw.Show()
	viewer.start()
	visible := func() (bool, win.RECT, string) {
		var r win.RECT
		if viewer.bar == nil || viewer.bar.notice == nil {
			return false, r, ""
		}
		hwnd := viewer.bar.notice.mw.Handle()
		win.GetWindowRect(hwnd, &r)
		return win.IsWindowVisible(hwnd), r, viewer.bar.notice.label.Text()
	}
	var problems []string
	go func() {
		defer viewer.mw.Synchronize(func() { viewer.mw.Close() })
		time.Sleep(3 * time.Second)
		viewer.mw.Synchronize(viewer.enterFullscreen)
		time.Sleep(1500 * time.Millisecond)
		viewer.onClipboardEvent(screenview.ClipboardEvent{Kind: screenview.ClipboardProgress, Outgoing: true, Summary: "an image", Done: 600 << 10, Total: 1758261})
		time.Sleep(700 * time.Millisecond)
		viewer.mw.Synchronize(func() {
			shown, r, text := visible()
			var bar win.RECT
			win.GetWindowRect(viewer.bar.mw.Handle(), &bar)
			t.Logf("progress note shown=%v at %+v (bar %+v): %q", shown, r, bar, text)
			if !shown || r.Top < bar.Bottom {
				problems = append(problems, "the progress note is not shown below the bar")
			}
			if path := os.Getenv("DESKFERRY_MANUAL_NOTICE_SHOT"); path != "" {
				area := image.Rect(int(bar.Left)-40, int(bar.Top), int(bar.Right)+40, int(r.Bottom)+8)
				if shot, err := screenview.CaptureArea(area); err == nil {
					if file, err := os.Create(path); err == nil {
						_ = png.Encode(file, shot)
						_ = file.Close()
					}
				}
			}
		})
		viewer.onClipboardEvent(screenview.ClipboardEvent{Kind: screenview.ClipboardApplied, Outgoing: true, Summary: "an image"})
		time.Sleep(700 * time.Millisecond)
		viewer.mw.Synchronize(func() {
			shown, _, text := visible()
			t.Logf("after arrival shown=%v: %q", shown, text)
			if !shown || text != "Copied an image to the Work PC." {
				problems = append(problems, "the arrival note is not shown")
			}
		})
		time.Sleep(barNoticeLinger + 500*time.Millisecond)
		viewer.mw.Synchronize(func() {
			if shown, _, _ := visible(); shown {
				problems = append(problems, "the note did not hide itself")
			}
			viewer.exitFullscreen()
			viewer.stop()
		})
		time.Sleep(500 * time.Millisecond)
	}()
	viewer.mw.Run()
	for _, problem := range problems {
		t.Error(problem)
	}
}
