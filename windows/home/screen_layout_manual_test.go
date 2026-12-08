//go:build windows

package homewindows

import (
	"image/png"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"deskferry/internal/screenview"
)

// TestManualViewerLayout opens the viewer in a window that is not maximized,
// logs where the toolbar's controls sit, and watches the picture area for
// size changes, which make the picture flash. Set
// DESKFERRY_MANUAL_LAYOUT_DESTINATION to a destination.
func TestManualViewerLayout(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_LAYOUT_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_LAYOUT_DESTINATION")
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
	if err := viewer.createWindow("DeskFerry layout test"); err != nil {
		t.Fatal(err)
	}
	width := 1300
	if value, err := strconv.Atoi(os.Getenv("DESKFERRY_MANUAL_LAYOUT_WIDTH")); err == nil {
		width = value
	}
	_ = viewer.mw.SetBoundsPixels(walk.Rectangle{X: 100, Y: 100, Width: width, Height: 800})
	// Count background erases and moves per window of this thread: an erase
	// fills the area before the picture is drawn again, which shows as a flash.
	erases := map[win.HWND]int{}
	moves := map[win.HWND]int{}
	counting := false
	user32 := windows.NewLazySystemDLL("user32.dll")
	hookProc := syscall.NewCallback(func(code int32, wParam, lParam uintptr) uintptr {
		if code >= 0 && counting {
			message := (*struct {
				LParam, WParam uintptr
				Message        uint32
				Hwnd           win.HWND
			})(*(*unsafe.Pointer)(unsafe.Pointer(&lParam)))
			switch message.Message {
			case win.WM_ERASEBKGND:
				erases[message.Hwnd]++
			case win.WM_WINDOWPOSCHANGED:
				moves[message.Hwnd]++
			}
		}
		next, _, _ := user32.NewProc("CallNextHookEx").Call(0, uintptr(code), wParam, lParam)
		return next
	})
	hook, _, _ := user32.NewProc("SetWindowsHookExW").Call(4, hookProc, 0, uintptr(windows.GetCurrentThreadId()))
	defer user32.NewProc("UnhookWindowsHookEx").Call(hook)
	time.AfterFunc(6*time.Second, func() { viewer.mw.Synchronize(func() { counting = true }) })
	viewer.mw.Show()
	viewer.start()
	rect := func(hwnd win.HWND) win.RECT {
		var r win.RECT
		win.GetWindowRect(hwnd, &r)
		return r
	}
	time.AfterFunc(6*time.Second, func() {
		viewer.mw.Synchronize(func() {
			for _, item := range []struct {
				name string
				hwnd win.HWND
			}{
				{"live button", viewer.liveButton.Handle()},
				{"zoom box", viewer.zoomBox.Handle()},
				{"display box", viewer.displayBox.Handle()},
				{"min fps box", viewer.minFPSBox.Handle()},
				{"sound box", viewer.qualityBox.Handle()},
				{"toolbar", win.GetParent(viewer.zoomBox.Handle())},
			} {
				r := rect(item.hwnd)
				t.Logf("%-12s top %d bottom %d centre %.1f", item.name, r.Top, r.Bottom, float64(r.Top+r.Bottom)/2)
			}
			var info struct {
				Size                          uint32
				Item, Button                  win.RECT
				State                         uint32
				HwndCombo, HwndItem, HwndList win.HWND
			}
			info.Size = uint32(unsafe.Sizeof(info))
			windows.NewLazySystemDLL("user32.dll").NewProc("GetComboBoxInfo").Call(uintptr(viewer.zoomBox.Handle()), uintptr(unsafe.Pointer(&info)))
			t.Logf("zoom box client item %+v button %+v; DPI %d", info.Item, info.Button, viewer.mw.DPI())
		})
	})
	// Watch the picture area: each change in its size redraws the picture.
	var changes []string
	stop := make(chan struct{})
	go func() {
		var last walk.Rectangle
		var lastWindow walk.Rectangle
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		start := time.Now()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			done := make(chan struct{})
			viewer.mw.Synchronize(func() {
				defer close(done)
				now, window := viewer.canvas.BoundsPixels(), viewer.viewport.BoundsPixels()
				if (now != last || window != lastWindow) && time.Since(start) > 6*time.Second {
					changes = append(changes, time.Since(start).Round(time.Millisecond).String()+": canvas "+rectString(now)+" viewport "+rectString(window)+" stats "+viewer.stats.Text())
				}
				last, lastWindow = now, window
			})
			<-done
		}
	}()
	time.AfterFunc(21*time.Second, func() {
		close(stop)
		viewer.mw.Synchronize(func() {
			counting = false
			name := func(hwnd win.HWND) string {
				switch hwnd {
				case viewer.canvas.Handle():
					return "canvas"
				case viewer.viewport.Handle():
					return "viewport"
				case viewer.mw.Handle():
					return "window"
				case viewer.stats.Handle():
					return "stats"
				case viewer.status.Handle():
					return "status"
				case win.GetParent(viewer.canvas.Handle()):
					return "canvas parent (scroll content)"
				case win.GetParent(viewer.zoomBox.Handle()):
					return "toolbar"
				case win.GetParent(viewer.stats.Handle()):
					return "status bar"
				}
				buffer := make([]uint16, 64)
				user32.NewProc("GetClassNameW").Call(uintptr(hwnd), uintptr(unsafe.Pointer(&buffer[0])), 64)
				return windows.UTF16ToString(buffer)
			}
			for hwnd, count := range erases {
				t.Logf("erased %-28s %#x %d times", name(hwnd), hwnd, count)
			}
			for hwnd, count := range moves {
				t.Logf("moved  %-28s %#x %d times", name(hwnd), hwnd, count)
			}
			t.Logf("picture area changed %d times in 15 s", len(changes))
			for _, change := range changes {
				t.Log("  " + change)
			}
			if path := os.Getenv("DESKFERRY_MANUAL_LAYOUT_SHOT"); path != "" {
				if shot, err := screenview.CaptureDesktop(); err == nil {
					if file, err := os.Create(path); err == nil {
						_ = png.Encode(file, shot)
						_ = file.Close()
					}
				}
			}
			viewer.mw.Close()
		})
	})
	viewer.mw.Run()
}

func rectString(r walk.Rectangle) string {
	return "(" + strconv.Itoa(r.X) + "," + strconv.Itoa(r.Y) + " " + strconv.Itoa(r.Width) + "x" + strconv.Itoa(r.Height) + ")"
}
