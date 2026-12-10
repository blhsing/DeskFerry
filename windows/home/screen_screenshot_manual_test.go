//go:build windows

package homewindows

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"deskferry/internal/clipdata"
	"deskferry/internal/screenview"
	"deskferry/internal/winclip"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// TestManualScreenshotToClipboard opens a viewer, picks Copy to clipboard
// in the camera's menu (by keyboard, as a person could) and checks the
// clipboard then holds the Work PC's screen as PNG, marked as this viewer's
// own copy so clipboard sync does not send it back. The clipboard and the
// destination's saved choice are put back afterwards. Set
// DESKFERRY_MANUAL_SCREENSHOT_DESTINATION to a destination;
// DESKFERRY_MANUAL_SCREENSHOT_SHOT saves a picture of the toolbar's end.
func TestManualScreenshotToClipboard(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_SCREENSHOT_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_SCREENSHOT_DESTINATION")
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
	saved, _ := winclip.Read()
	defer func() {
		if saved != nil {
			_ = winclip.Write(saved, os.TempDir())
		}
	}()
	before := loadViewerSettings().Toggles[strings.ToLower(name)]
	defer func() { _ = saveViewerToggle(name, func(t *viewerToggles) { *t = before }) }()
	_ = saveViewerToggle(name, func(t *viewerToggles) {
		t.ScreenshotToClipboard = boolOf(false)
		t.Control, t.Privacy, t.Microphone, t.Fullscreen, t.Split = boolOf(false), boolOf(false), boolOf(false), boolOf(false), boolOf(false)
	})
	viewer := &screenViewer{owner: &clientApp{cfg: cfg}, cfg: cfg, inputs: make(chan screenview.InputEvent, 2048)}
	if err := viewer.createWindow("DeskFerry screenshot test"); err != nil {
		t.Fatal(err)
	}
	viewer.mw.Show()
	viewer.start()
	var problems []string
	go func() {
		defer viewer.mw.Synchronize(func() { viewer.mw.Close() })
		time.Sleep(8 * time.Second)
		viewer.mw.Synchronize(func() {
			t.Logf("camera before: %q", viewer.cameraButton.Name())
			if path := os.Getenv("DESKFERRY_MANUAL_SCREENSHOT_SHOT"); path != "" {
				var r win.RECT
				win.GetWindowRect(viewer.cameraMenu.Handle(), &r)
				if shot, err := screenview.CaptureArea(rectAround(r, 120, 10)); err == nil {
					if file, err := os.Create(path); err == nil {
						_ = png.Encode(file, shot)
						_ = file.Close()
					}
				}
			}
			// Choose the first item, Copy to clipboard, once the menu opens.
			go func() {
				class, _ := syscall.UTF16PtrFromString("#32768")
				for i := 0; i < 50; i++ {
					time.Sleep(100 * time.Millisecond)
					menu, _, _ := findWindowW.Call(uintptr(unsafe.Pointer(class)), 0)
					if menu != 0 {
						win.PostMessage(win.HWND(menu), win.WM_KEYDOWN, win.VK_DOWN, 0)
						win.PostMessage(win.HWND(menu), win.WM_KEYDOWN, win.VK_RETURN, 0)
						return
					}
				}
			}()
			viewer.showScreenshotMenu(viewer.cameraMenu)
			t.Logf("camera after: %q", viewer.cameraButton.Name())
			if !viewer.screenshotToClipboard() {
				problems = append(problems, "choosing Copy to clipboard was not remembered")
			}
			data, err := winclip.Read()
			if err != nil || data == nil {
				problems = append(problems, "the clipboard has no screenshot")
				return
			}
			var picture []byte
			for _, item := range data.Items {
				if item.Format == clipdata.PNG {
					picture = item.Data
				}
			}
			if picture == nil {
				problems = append(problems, "the clipboard has no PNG")
				return
			}
			config, err := png.DecodeConfig(bytes.NewReader(picture))
			frame, _, _ := viewer.liveClient().Snapshot()
			t.Logf("clipboard PNG %dx%d (%d bytes); frame %v", config.Width, config.Height, len(picture), frame.Bounds())
			if err != nil || config.Width != frame.Bounds().Dx() || config.Height != frame.Bounds().Dy() {
				problems = append(problems, "the clipboard PNG is not the Work PC's screen")
			}
			viewer.clip.mu.Lock()
			own := viewer.clip.ownSeq
			viewer.clip.mu.Unlock()
			if own != winclip.Sequence() {
				problems = append(problems, "the screenshot is not marked as this viewer's own copy")
			}
			viewer.stop()
		})
		time.Sleep(time.Second)
	}()
	viewer.mw.Run()
	for _, problem := range problems {
		t.Error(problem)
	}
}

var findWindowW = windows.NewLazySystemDLL("user32.dll").NewProc("FindWindowW")

// rectAround is r widened by left pixels to the left and by pad all round.
func rectAround(r win.RECT, left, pad int) image.Rectangle {
	return image.Rect(int(r.Left)-left, int(r.Top)-pad, int(r.Right)+pad, int(r.Bottom)+pad)
}
