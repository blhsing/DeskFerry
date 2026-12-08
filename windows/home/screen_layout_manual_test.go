//go:build windows

package homewindows

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"runtime"
	"strconv"
	"strings"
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
			if container := viewer.zoomBox.Parent(); container != nil {
				for i := 0; i < container.Children().Len(); i++ {
					if label, ok := container.Children().At(i).(*walk.Label); ok {
						r := rect(label.Handle())
						t.Logf("label %-8q width %d (DPI %d)", label.Text(), r.Right-r.Left, label.DPI())
					}
				}
			}
			// Move the window to another monitor, as a person dragging it
			// there would: its DPI may change.
			if place := os.Getenv("DESKFERRY_MANUAL_LAYOUT_PLACE"); place != "" {
				var x, y, w, h int32
				fmt.Sscanf(place, "%d,%d,%d,%d", &x, &y, &w, &h)
				win.SetWindowPos(viewer.mw.Handle(), 0, x, y, w, h, win.SWP_NOZORDER)
				t.Logf("placed the window at %s (DPI %d)", place, viewer.mw.DPI())
			} else if os.Getenv("DESKFERRY_MANUAL_LAYOUT_MOVE") != "" {
				if locals := screenview.LocalDisplays(); len(locals) > 1 {
					other := locals[1]
					win.SetWindowPos(viewer.mw.Handle(), 0, int32(other.X+100), int32(other.Y+100), 0, 0, win.SWP_NOSIZE|win.SWP_NOZORDER)
					t.Logf("moved the window to %s", other.Name)
				}
			}
			if os.Getenv("DESKFERRY_MANUAL_LAYOUT_PLACE") == "" {
				win.ShowWindow(viewer.mw.Handle(), win.SW_MAXIMIZE)
				t.Log("maximized the window")
			}
			go func() {
				// Full screen and back: labels clipped after leaving it.
				time.Sleep(1500 * time.Millisecond)
				viewer.mw.Synchronize(viewer.enterFullscreen)
				time.Sleep(3 * time.Second)
				viewer.mw.Synchronize(viewer.exitFullscreen)
				time.Sleep(1500 * time.Millisecond)
				viewer.mw.Synchronize(func() {
					if container := viewer.zoomBox.Parent(); container != nil {
						for i := 0; i < container.Children().Len(); i++ {
							if label, ok := container.Children().At(i).(*walk.Label); ok {
								r := rect(label.Handle())
								t.Logf("after full screen: label %-8q width %d (DPI %d)", label.Text(), r.Right-r.Left, label.DPI())
							}
						}
					}
					viewer.mw.RequestLayout()
				})
				time.Sleep(700 * time.Millisecond)
				viewer.mw.Synchronize(func() {
					if container := viewer.zoomBox.Parent(); container != nil {
						for i := 0; i < container.Children().Len(); i++ {
							if label, ok := container.Children().At(i).(*walk.Label); ok {
								r := rect(label.Handle())
								t.Logf("after a relayout: label %-8q width %d", label.Text(), r.Right-r.Left)
							}
						}
					}
					if path := os.Getenv("DESKFERRY_MANUAL_LAYOUT_SHOT"); path != "" {
						r := rect(win.GetParent(viewer.zoomBox.Handle()))
						if shot, err := screenview.CaptureArea(image.Rect(int(r.Left), int(r.Top), int(r.Right), int(r.Bottom))); err == nil {
							if file, err := os.Create(strings.TrimSuffix(path, ".png") + "-moved-toolbar.png"); err == nil {
								_ = png.Encode(file, shot)
								_ = file.Close()
							}
						}
					}
				})
			}()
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
	time.AfterFunc(20*time.Second, func() { viewer.mw.Synchronize(viewer.activateWindow) })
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
			picture, area := viewer.canvas.BoundsPixels(), viewer.viewport.ClientBoundsPixels()
			t.Logf("picture %s in area %s", rectString(picture), rectString(area))
			if left, right := picture.X, area.Width-picture.X-picture.Width; picture.Width < area.Width && (left-right > 4 || right-left > 4) {
				t.Errorf("the picture is not centred: %d px left, %d px right", left, right)
			}
			if top, bottom := picture.Y, area.Height-picture.Y-picture.Height; picture.Height < area.Height && (top-bottom > 4 || bottom-top > 4) {
				t.Errorf("the picture is not centred: %d px above, %d px below", top, bottom)
			}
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

// textWidth measures a label's text with the font its window really uses.
func textWidth(label *walk.Label) int {
	static := win.GetWindow(label.Handle(), win.GW_CHILD)
	if static == 0 {
		static = label.Handle()
	}
	hdc := win.GetDC(static)
	defer win.ReleaseDC(static, hdc)
	font := win.HGDIOBJ(win.SendMessage(static, win.WM_GETFONT, 0, 0))
	previous := win.SelectObject(hdc, font)
	defer win.SelectObject(hdc, previous)
	text, _ := syscall.UTF16FromString(label.Text())
	var size win.SIZE
	win.GetTextExtentPoint32(hdc, &text[0], int32(len(text)-1), &size)
	return int(size.CX)
}
