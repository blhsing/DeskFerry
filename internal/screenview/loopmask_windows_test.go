//go:build windows

package screenview

import (
	"image"
	"os"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// TestManualLoopMaskFindsTaggedViewers opens a window tagged as a viewer of
// "loop-test-pc" on this PC and checks that a frame captured for a session
// viewed from that PC blacks it out with the note, and that one viewed from
// another PC does not. Set DESKFERRY_MANUAL_LOOPMASK=1 to run it.
func TestManualLoopMaskFindsTaggedViewers(t *testing.T) {
	if os.Getenv("DESKFERRY_MANUAL_LOOPMASK") == "" {
		t.Skip("set DESKFERRY_MANUAL_LOOPMASK=1 to open a window on this PC")
	}
	user32 := windows.NewLazySystemDLL("user32.dll")
	kernel32 := windows.NewLazySystemDLL("kernel32.dll")
	class, _ := syscall.UTF16PtrFromString("STATIC")
	title, _ := syscall.UTF16PtrFromString("DeskFerry loop mask test")
	hwnd := win.CreateWindowEx(win.WS_EX_TOPMOST, class, title, win.WS_POPUP|win.WS_VISIBLE, 200, 200, 800, 500, 0, 0, 0, nil)
	if hwnd == 0 {
		t.Fatal("create the test window")
	}
	defer win.DestroyWindow(hwnd)
	name, _ := syscall.UTF16PtrFromString("loop-test-pc")
	atom, _, _ := kernel32.NewProc("GlobalAddAtomW").Call(uintptr(unsafe.Pointer(name)))
	defer kernel32.NewProc("GlobalDeleteAtom").Call(atom)
	user32.NewProc("SetPropW").Call(uintptr(hwnd), uintptr(unsafe.Pointer(loopPropOf)), atom)
	defer user32.NewProc("RemovePropW").Call(uintptr(hwnd), uintptr(unsafe.Pointer(loopPropOf)))
	time.Sleep(300 * time.Millisecond)

	areas := loopViewerAreas("LOOP-TEST-PC")
	t.Logf("areas: %v", areas)
	if len(areas) == 0 {
		t.Fatal("the tagged window was not found")
	}
	if others := loopViewerAreas("another-pc"); len(others) != 0 {
		t.Fatalf("a session from another PC hid %v", others)
	}
	setSharedOrigin(image.Point{})
	frame := image.NewRGBA(image.Rect(0, 0, 1600, 1000))
	for i := range frame.Pix {
		frame.Pix[i] = 128
	}
	source := &liveSource{}
	masked, changed := source.MaskLoops("loop-test-pc", frame)
	if !changed || masked == frame {
		t.Fatal("the frame was not masked")
	}
	if c := masked.RGBAAt(210, 210); c.R != 0 {
		t.Fatalf("inside the viewer: %v, want black", c)
	}
	if c := masked.RGBAAt(100, 100); c.R != 128 {
		t.Fatalf("outside the viewer: %v, want the frame", c)
	}
	lit := 0
	for y := 200; y < 700; y++ {
		for x := 200; x < 1000; x++ {
			if masked.RGBAAt(x, y).R > 100 {
				lit++
			}
		}
	}
	if lit == 0 {
		t.Fatal("no note was drawn in the black area")
	}
	if _, again := source.MaskLoops("loop-test-pc", frame); again {
		t.Fatal("the same areas were reported as changed")
	}
}
