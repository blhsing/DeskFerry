//go:build windows

package homewindows

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"deskferry/internal/screenview"
	"deskferry/windows/uikit"
)

// TestManualViewerToolbar opens a viewer window that connects to nothing,
// puts its toolbar through the session states, saves a PNG of the window for
// each into the folder named by DESKFERRY_MANUAL_TOOLBAR, and checks that the
// toolbar is one row, that each drop-down is as wide as its widest value
// needs (to within one layout unit), and that disabled buttons can still show
// their tooltips.
//
// The test asks for per-monitor DPI awareness, which the app has, so the
// window is drawn at its monitor's DPI. Set DESKFERRY_MANUAL_TOOLBAR_DPI=96 to
// run DPI-unaware instead, which draws the window at 100% on any monitor.
func TestManualViewerToolbar(t *testing.T) {
	folder := os.Getenv("DESKFERRY_MANUAL_TOOLBAR")
	if folder == "" {
		t.Skip("set DESKFERRY_MANUAL_TOOLBAR to a folder to open a viewer window on this PC and save pictures of it")
	}
	runtime.LockOSThread()
	if os.Getenv("DESKFERRY_MANUAL_TOOLBAR_DPI") != "96" {
		windows.NewLazySystemDLL("user32.dll").NewProc("SetProcessDpiAwarenessContext").Call(^uintptr(3)) // PER_MONITOR_AWARE_V2
	}
	activateAppManifest(t)
	viewer := &screenViewer{owner: &clientApp{}, inputs: make(chan screenview.InputEvent, 16)}
	if err := viewer.createWindow("DeskFerry viewer toolbar test"); err != nil {
		t.Fatal(err)
	}
	hwnd := viewer.mw.Handle()
	dpi := viewer.mw.DPI()
	scale := func(value int) int32 { return int32(walk.IntFrom96DPI(value, dpi)) }
	win.SetWindowPos(hwnd, 0, 40, 40, scale(1100), scale(300), win.SWP_NOZORDER|win.SWP_NOACTIVATE)
	win.ShowWindow(hwnd, win.SW_SHOWNOACTIVATE)

	controlling := toolbarState{running: true, connected: true, controlAllowed: true, controlling: true, canSyncClip: true, canSound: true, canMic: true, clipboardSync: true, sound: true, mic: true}
	viewing := controlling
	viewing.controlling, viewing.mic = false, false
	allOff := controlling
	allOff.clipboardSync, allOff.sound, allOff.mic = false, false, false
	steps := []struct {
		name   string
		state  toolbarState
		status string
		stats  string
		width  int
	}{
		{"1-stopped", toolbarState{clipboardSync: true, sound: true}, "Screen stopped. Select Start to view the Work PC again.", "", 1100},
		{"2-viewing", viewing, "Live. Select Take control to use the Work PC's mouse and keyboard.", "Live · 1920x1080 · 30 fps · 2.10 Mbit/s · lossless", 1100},
		{"3-controlling", controlling, "Controlling the Work PC. Press Ctrl+Alt+Shift+C or select Release control to stop.", "Live · 1920x1080 · 60 fps · 4.85 Mbit/s · lossless", 1100},
		{"4-controlling-all-off", allOff, "Controlling the Work PC. Press Ctrl+Alt+Shift+C or select Release control to stop.", "Live · 1920x1080 · 60 fps · 4.85 Mbit/s · lossless", 1100},
		{"5-narrowest", viewing, "Live. Select Take control to use the Work PC's mouse and keyboard.", "Live · 1920x1080 · 30 fps · 2.10 Mbit/s · lossless", 1},
	}
	var failures []string
	fail := func(format string, args ...any) {
		t.Errorf(format, args...)
		failures = append(failures, format)
	}
	check := func(name string) {
		bar := viewer.liveButton.Parent().AsWindowBase().BoundsPixels()
		t.Logf("%s: dpi %d; window %v; toolbar %dx%d; status bar height %d", name, dpi, viewer.mw.BoundsPixels().Size(), bar.Width, bar.Height,
			viewer.status.Parent().AsWindowBase().BoundsPixels().Height)
		if want := int(scale(uikit.IconButtonSize + 2*uikit.Space4)); bar.Height != want {
			fail("%s: the toolbar is %d pixels high, want one %d-pixel row", name, bar.Height, want)
		}
		right := 0
		for _, button := range []*uikit.IconButton{viewer.liveButton, viewer.control, viewer.cadButton, viewer.clipSync, viewer.soundButton, viewer.micButton, viewer.fullButton} {
			bounds := button.BoundsPixels()
			if bounds.Width != int(scale(uikit.IconButtonSize)) || bounds.Height != bounds.Width {
				fail("%s: button %q is %dx%d", name, button.Name(), bounds.Width, bounds.Height)
			}
			if button.ToolTipText() == "" {
				fail("%s: button %q has no tooltip", name, button.Name())
			}
			if !win.IsWindowEnabled(button.Handle()) {
				fail("%s: button %q is a disabled window, so it cannot show its tooltip", name, button.Name())
			}
			right = max(right, bounds.X+bounds.Width)
		}
		// Nothing but the Save PNG button and the right margin follows Full screen.
		if spare := bar.Width - right - int(scale(uikit.Space4+uikit.IconButtonSize+uikit.Space12)); spare < 0 {
			fail("%s: the toolbar is %d pixels too narrow for its buttons", name, -spare)
		}
		for label, box := range map[string]*walk.ComboBox{"Zoom": viewer.zoomBox, "Min fps": viewer.minFPSBox} {
			widest, room := comboTextFit(box)
			t.Logf("%s: %s is %d pixels wide; its widest value needs %d of the %d pixels for text", name, label, box.BoundsPixels().Width, widest, room)
			// walk lays out in whole 1/96 inch units, so the box may be up
			// to one unit wider than measured.
			if room < widest || room > widest+int(scale(2)) {
				fail("%s: %s has room for %d pixels of text but its widest value needs %d", name, label, room, widest)
			}
		}
	}
	go func() {
		time.Sleep(800 * time.Millisecond)
		for _, step := range steps {
			done := make(chan struct{})
			viewer.mw.Synchronize(func() {
				win.SetWindowPos(hwnd, 0, 0, 0, scale(step.width), scale(300), win.SWP_NOMOVE|win.SWP_NOZORDER|win.SWP_NOACTIVATE)
				viewer.showToolbar(step.state.buttons())
				_ = viewer.status.SetText(step.status)
				_ = viewer.stats.SetText(step.stats)
				close(done)
			})
			<-done
			time.Sleep(700 * time.Millisecond)
			done = make(chan struct{})
			viewer.mw.Synchronize(func() {
				check(step.name)
				if err := saveWindowPNG(hwnd, filepath.Join(folder, step.name+".png")); err != nil {
					fail("%s: %v", step.name, err)
				}
				close(done)
			})
			<-done
		}
		viewer.mw.Synchronize(func() { viewer.mw.Close() })
	}()
	viewer.mw.Run()
	if len(failures) > 0 {
		t.Fatalf("%d toolbar checks failed", len(failures))
	}
}

// comboTextFit returns the width of the widest text an editable combo box
// shows and the room its edit control has for text, in pixels.
func comboTextFit(box *walk.ComboBox) (widest, room int) {
	hwnd := box.Handle()
	edit := win.GetWindow(hwnd, win.GW_CHILD)
	hdc := win.GetDC(hwnd)
	defer win.ReleaseDC(hwnd, hdc)
	previous := win.SelectObject(hdc, win.HGDIOBJ(win.SendMessage(hwnd, win.WM_GETFONT, 0, 0)))
	defer win.SelectObject(hdc, previous)
	texts := []string{widestZoomText}
	if model, ok := box.Model().([]string); ok {
		texts = append(texts, model...)
	}
	for _, text := range texts {
		units := syscall.StringToUTF16(text)
		var size win.SIZE
		if win.GetTextExtentPoint32(hdc, &units[0], int32(len(units)-1), &size) {
			widest = max(widest, int(size.CX))
		}
	}
	var rect win.RECT
	win.SendMessage(edit, win.EM_GETRECT, 0, uintptr(unsafe.Pointer(&rect)))
	return widest, int(rect.Right - rect.Left)
}

// saveWindowPNG saves a picture of a window, drawn by the window itself, so
// it is complete even when other windows cover it.
func saveWindowPNG(hwnd win.HWND, path string) error {
	var rect win.RECT
	win.GetWindowRect(hwnd, &rect)
	width, height := int(rect.Right-rect.Left), int(rect.Bottom-rect.Top)
	screen := win.GetDC(0)
	defer win.ReleaseDC(0, screen)
	memory := win.CreateCompatibleDC(screen)
	defer win.DeleteDC(memory)
	bitmap, pixels := createFrameDIB(width, height)
	if bitmap == 0 {
		return syscall.EINVAL
	}
	defer win.DeleteObject(win.HGDIOBJ(bitmap))
	previous := win.SelectObject(memory, win.HGDIOBJ(bitmap))
	const renderFullContent = 2
	windows.NewLazySystemDLL("user32.dll").NewProc("PrintWindow").Call(uintptr(hwnd), uintptr(memory), renderFullContent)
	win.SelectObject(memory, previous)
	picture := image.NewRGBA(image.Rect(0, 0, width, height))
	for index := 0; index+3 < len(pixels); index += 4 {
		picture.Pix[index], picture.Pix[index+1], picture.Pix[index+2], picture.Pix[index+3] = pixels[index+2], pixels[index+1], pixels[index], 255
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return png.Encode(file, picture)
}
