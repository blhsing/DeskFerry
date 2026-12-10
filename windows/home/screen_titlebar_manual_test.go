//go:build windows

package homewindows

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"runtime"
	"strconv"
	"testing"
	"time"
	"unsafe"

	"deskferry/internal/screenview"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// TestManualViewerTitleBar opens the Screen Viewer (no session) and checks
// its controls act as the title bar: what each part is under the pointer,
// restored and maximized, and that a maximized window's controls are not
// cut off. Set DESKFERRY_MANUAL_TITLEBAR_SHOT to a PNG path prefix for
// pictures of the top of the window; DESKFERRY_MANUAL_TITLEBAR_X and _Y
// place it (default 100, 100).
func TestManualViewerTitleBar(t *testing.T) {
	shot := os.Getenv("DESKFERRY_MANUAL_TITLEBAR_SHOT")
	if shot == "" {
		t.Skip("set DESKFERRY_MANUAL_TITLEBAR_SHOT")
	}
	runtime.LockOSThread()
	windows.NewLazySystemDLL("user32.dll").NewProc("SetProcessDpiAwarenessContext").Call(^uintptr(3))
	activateAppManifest(t)
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	viewer := &screenViewer{owner: &clientApp{cfg: cfg}, cfg: cfg, inputs: make(chan screenview.InputEvent, 2048)}
	if err := viewer.createWindow("DeskFerry title bar test"); err != nil {
		t.Fatal(err)
	}
	x, y := 100, 100
	if value, err := strconv.Atoi(os.Getenv("DESKFERRY_MANUAL_TITLEBAR_X")); err == nil {
		x = value
	}
	if value, err := strconv.Atoi(os.Getenv("DESKFERRY_MANUAL_TITLEBAR_Y")); err == nil {
		y = value
	}
	hwnd := viewer.mw.Handle()
	win.SetWindowPos(hwnd, 0, int32(x), int32(y), 1300, 760, win.SWP_NOZORDER)
	viewer.mw.Show()
	hit := func(px, py int32) uintptr {
		// Ask the deepest of the viewer's windows under the point, then its
		// parents while one is transparent, as Windows does.
		target := hwnd
		for {
			point := win.POINT{X: px, Y: py}
			win.ScreenToClient(target, &point)
			child, _, _ := childWindowFromPointEx.Call(uintptr(target), uintptr(uint32(point.X))|uintptr(uint32(point.Y))<<32, 1)
			if child == 0 || win.HWND(child) == target {
				break
			}
			target = win.HWND(child)
		}
		for target != 0 {
			result := win.SendMessage(target, 0x0084, 0, uintptr(uint32(uint16(px))|uint32(uint16(py))<<16))
			if result != ^uintptr(0) {
				return result
			}
			target = win.GetParent(target)
		}
		return 0
	}
	rectOf := func(h win.HWND) win.RECT {
		var r win.RECT
		win.GetWindowRect(h, &r)
		return r
	}
	var problems []string
	expect := func(what string, got, want uintptr) {
		t.Logf("%-34s hit %d (want %d)", what, got, want)
		if got != want {
			problems = append(problems, fmt.Sprintf("%s: hit %d, want %d", what, got, want))
		}
	}
	capture := func(name string) {
		if picture := printWindowTop(hwnd, 120); picture != nil {
			if file, err := os.Create(shot + "-" + name + ".png"); err == nil {
				_ = png.Encode(file, picture)
				_ = file.Close()
			}
		}
	}
	checks := func(state string, top bool) {
		r := rectOf(hwnd)
		zoom := rectOf(viewer.zoomBox.Handle())
		canvas := rectOf(viewer.viewport.Handle())
		var client win.RECT
		win.GetClientRect(hwnd, &client)
		origin := win.POINT{}
		win.ClientToScreen(hwnd, &origin)
		t.Logf("%s: window %+v, client top on screen %d, zoom box %+v", state, r, origin.Y, zoom)
		strip := win.GetParent(viewer.titleButtons[0])
		t.Logf("%s: strip %+v, inner %+v, min button %+v, viewport %+v", state, rectOf(strip), rectOf(win.GetParent(viewer.zoomBox.Handle())), rectOf(viewer.titleButtons[0]), canvas)
		stripMid := (zoom.Top + zoom.Bottom) / 2
		expect(state+" empty strip", hit(rectOf(viewer.titleButtons[0]).Left-20, stripMid), 2)
		expect(state+" zoom box", hit((zoom.Left+zoom.Right)/2, stripMid), 1)
		expect(state+" picture", hit((canvas.Left+canvas.Right)/2, (canvas.Top+canvas.Bottom)/2), 1)
		max := rectOf(viewer.titleButtons[1])
		expect(state+" maximize button", hit((max.Left+max.Right)/2, (max.Top+max.Bottom)/2), 9)
		closeRect := rectOf(viewer.titleButtons[2])
		expect(state+" close button", hit((closeRect.Left+closeRect.Right)/2, (closeRect.Top+closeRect.Bottom)/2), 1)
		if top {
			expect(state+" top edge", hit((r.Left+r.Right)/2, origin.Y+1), 12)
		}
	}
	go func() {
		defer viewer.mw.Synchronize(func() { viewer.mw.Close() })
		time.Sleep(1500 * time.Millisecond)
		viewer.mw.Synchronize(func() {
			checks("restored", true)
			capture("restored")
			// Press the maximize button as Windows reports it: through the
			// window's own non-client messages.
			max := rectOf(viewer.titleButtons[1])
			at := uintptr(uint32(uint16((max.Left+max.Right)/2)) | uint32(uint16((max.Top+max.Bottom)/2))<<16)
			win.SendMessage(hwnd, 0x00A1, 9, at)
			win.SendMessage(hwnd, 0x00A2, 9, at)
		})
		time.Sleep(1500 * time.Millisecond)
		viewer.mw.Synchronize(func() {
			checks("maximized", false)
			if !viewer.maximizeButton.ShowsRestore() {
				problems = append(problems, "the maximize button does not show restore while maximized")
			}
			// The controls must start inside the monitor's work area.
			monitor := win.MonitorFromWindow(hwnd, win.MONITOR_DEFAULTTONEAREST)
			var info win.MONITORINFO
			info.CbSize = uint32(unsafe_Sizeof_MONITORINFO)
			win.GetMonitorInfo(monitor, &info)
			origin := win.POINT{}
			win.ClientToScreen(hwnd, &origin)
			t.Logf("maximized: client top %d, work area top %d", origin.Y, info.RcWork.Top)
			if origin.Y != info.RcWork.Top {
				problems = append(problems, fmt.Sprintf("maximized client top %d, work area top %d", origin.Y, info.RcWork.Top))
			}
			capture("maximized")
			if !win.IsZoomed(hwnd) {
				problems = append(problems, "the maximize button did not maximize")
			}
			// Restore with the same button, then minimize and close with
			// theirs, clicked as a mouse would.
			max := rectOf(viewer.titleButtons[1])
			at := uintptr(uint32(uint16((max.Left+max.Right)/2)) | uint32(uint16((max.Top+max.Bottom)/2))<<16)
			win.SendMessage(hwnd, 0x00A1, 9, at)
			win.SendMessage(hwnd, 0x00A2, 9, at)
			if win.IsZoomed(hwnd) {
				problems = append(problems, "the restore button did not restore")
			}
			click := func(button win.HWND) {
				win.SendMessage(button, win.WM_LBUTTONDOWN, 1, 0x000A000A)
				win.SendMessage(button, win.WM_LBUTTONUP, 0, 0x000A000A)
			}
			click(viewer.titleButtons[0])
			if !win.IsIconic(hwnd) {
				problems = append(problems, "the minimize button did not minimize")
			}
			win.ShowWindow(hwnd, win.SW_RESTORE)
			click(viewer.titleButtons[2])
		})
		time.Sleep(800 * time.Millisecond)
		viewer.mw.Synchronize(func() {
			if win.IsWindowVisible(hwnd) {
				problems = append(problems, "the close button did not close the window")
			}
		})
	}()
	viewer.mw.Run()
	for _, problem := range problems {
		t.Error(problem)
	}
}

var childWindowFromPointEx = windows.NewLazySystemDLL("user32.dll").NewProc("ChildWindowFromPointEx")

// unsafe_Sizeof_MONITORINFO is the size of MONITORINFO.
const unsafe_Sizeof_MONITORINFO = 40


var procPrintWindow = windows.NewLazySystemDLL("user32.dll").NewProc("PrintWindow")

// printWindowTop renders the top height pixels of a window, even when other
// windows cover it.
func printWindowTop(hwnd win.HWND, height int) *image.RGBA {
	var r win.RECT
	win.GetWindowRect(hwnd, &r)
	width, full := int(r.Right-r.Left), int(r.Bottom-r.Top)
	screen := win.GetDC(0)
	defer win.ReleaseDC(0, screen)
	dc := win.CreateCompatibleDC(screen)
	defer win.DeleteDC(dc)
	header := win.BITMAPINFOHEADER{BiSize: uint32(unsafe.Sizeof(win.BITMAPINFOHEADER{})), BiWidth: int32(width), BiHeight: -int32(full), BiPlanes: 1, BiBitCount: 32, BiCompression: win.BI_RGB}
	var bits unsafe.Pointer
	bitmap := win.CreateDIBSection(screen, &header, win.DIB_RGB_COLORS, &bits, 0, 0)
	if bitmap == 0 {
		return nil
	}
	defer win.DeleteObject(win.HGDIOBJ(bitmap))
	previous := win.SelectObject(dc, win.HGDIOBJ(bitmap))
	procPrintWindow.Call(uintptr(hwnd), uintptr(dc), 2)
	win.SelectObject(dc, previous)
	pixels := unsafe.Slice((*byte)(bits), width*full*4)
	picture := image.NewRGBA(image.Rect(0, 0, width, min(height, full)))
	for y := 0; y < picture.Rect.Dy(); y++ {
		for x := 0; x < width; x++ {
			i := (y*width + x) * 4
			o := picture.PixOffset(x, y)
			picture.Pix[o], picture.Pix[o+1], picture.Pix[o+2], picture.Pix[o+3] = pixels[i+2], pixels[i+1], pixels[i], 255
		}
	}
	return picture
}
