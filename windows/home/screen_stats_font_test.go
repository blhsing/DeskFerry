//go:build windows

package homewindows

import (
	"runtime"
	"testing"
	"unsafe"

	"deskferry/internal/screenview"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

var procGetObjectW = windows.NewLazySystemDLL("gdi32.dll").NewProc("GetObjectW")

// fontHeight is the height of the font a control uses; 0 when the font
// handle no longer exists.
func fontHeight(hwnd win.HWND) int32 {
	font := win.SendMessage(hwnd, win.WM_GETFONT, 0, 0)
	if font == 0 {
		return 0
	}
	var logfont win.LOGFONT
	procGetObjectW.Call(font, unsafe.Sizeof(logfont), uintptr(unsafe.Pointer(&logfont)))
	return logfont.LfHeight
}

// TestStatsLineKeepsTheCaptionFont: painting the frame-rate line once a
// second disposed walk's shared caption font, so the toolbar labels and the
// status line lost their font and Windows drew them bold and too big.
func TestStatsLineKeepsTheCaptionFont(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	activateAppManifest(t)
	viewer := &screenViewer{owner: &clientApp{}, inputs: make(chan screenview.InputEvent, 16)}
	if err := viewer.createWindow("DeskFerry font test"); err != nil {
		t.Fatal(err)
	}
	defer viewer.mw.Dispose()
	viewer.mw.Show()
	defer viewer.mw.Hide()
	// walk's Label wraps a Win32 static control, which holds the font.
	status := win.GetWindow(viewer.status.Handle(), win.GW_CHILD)
	before := fontHeight(status)
	if before == 0 {
		t.Fatal("the status line has no font to begin with")
	}
	_ = viewer.stats.SetText("Live · 1920x1080 · 30 fps")
	for i := 0; i < 3; i++ {
		canvas, err := viewer.stats.widget.CreateCanvas()
		if err != nil {
			t.Fatal(err)
		}
		if err := viewer.stats.paint(canvas); err != nil {
			t.Fatal(err)
		}
		canvas.Dispose()
	}
	if after := fontHeight(status); after != before {
		t.Fatalf("status line font height %d after painting the stats line, was %d: its font was deleted", after, before)
	}
}
