//go:build windows

package sharebanner

import (
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"github.com/lxn/win"

	"deskferry/internal/screenview"
)

// TestManualBannersDoNotOverlap shows three banners on this PC, checks that
// they sit side by side in one row centred at the top of the main work area,
// then closes the first and checks that the other two close up around the
// centre at once. Set DESKFERRY_MANUAL_BANNERS=1 to run it, and
// DESKFERRY_MANUAL_BANNERS_SHOT to a folder for screenshots.
func TestManualBannersDoNotOverlap(t *testing.T) {
	if os.Getenv("DESKFERRY_MANUAL_BANNERS") == "" {
		t.Skip("set DESKFERRY_MANUAL_BANNERS=1 to show banners on this PC")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	show := func(state screenview.SessionState) chan screenview.SessionState {
		states := make(chan screenview.SessionState, 1)
		states <- state
		go func() {
			runtime.LockOSThread()
			Run(ctx, states, Actions{StopControl: func() {}, StopSharing: func() {}})
		}()
		return states
	}
	visible := func() []win.RECT {
		var rects []win.RECT
		var previous uintptr
		for {
			hwnd, _, _ := procFindWindowExW.Call(0, previous, uintptr(unsafe.Pointer(classNamePtr)), 0)
			if hwnd == 0 {
				return rects
			}
			previous = hwnd
			var rect win.RECT
			if win.IsWindowVisible(win.HWND(hwnd)) && win.GetWindowRect(win.HWND(hwnd), &rect) {
				rects = append(rects, rect)
			}
		}
	}
	work := primaryWorkArea()
	centre := (work.Left + work.Right) / 2
	check := func(step string, want int) {
		rects := visible()
		t.Logf("%s: %+v", step, rects)
		if len(rects) != want {
			t.Fatalf("%s: %d banners visible; want %d", step, len(rects), want)
		}
		left, right := rects[0].Left, rects[0].Right
		for i, a := range rects {
			left, right = min(left, a.Left), max(right, a.Right)
			if a.Top != rects[0].Top {
				t.Errorf("%s: banners at heights %d and %d; want one row", step, rects[0].Top, a.Top)
			}
			for _, b := range rects[i+1:] {
				if a.Left < b.Right && b.Left < a.Right && a.Top < b.Bottom && b.Top < a.Bottom {
					t.Errorf("%s: banners %+v and %+v overlap", step, a, b)
				}
			}
		}
		if middle := (left + right) / 2; middle-centre > 2 || centre-middle > 2 {
			t.Errorf("%s: the row spans %d..%d, centred at %d; want the screen centre %d", step, left, right, middle, centre)
		}
		if dir := os.Getenv("DESKFERRY_MANUAL_BANNERS_SHOT"); dir != "" {
			if shot, err := screenview.CaptureArea(image.Rect(int(work.Left), int(work.Top), int(work.Right), int(work.Top)+200)); err == nil {
				if file, err := os.Create(filepath.Join(dir, step+".png")); err == nil {
					_ = png.Encode(file, shot)
					_ = file.Close()
				}
			}
		}
	}
	person := show(screenview.SessionState{ClientName: "m50-ben_hsing", ClientKind: "viewer", ControlActive: true, Live: true})
	time.Sleep(time.Second)
	agent := show(screenview.SessionState{ClientName: "DeskFerry agent", ClientKind: "agent", ControlActive: true, Live: true})
	time.Sleep(time.Second)
	third := show(screenview.SessionState{ClientName: "blhsing-px13", ClientKind: "viewer", Live: true})
	time.Sleep(time.Second)
	check("three", 3)
	// Closing the first: the others close up around the centre at once,
	// well within the 2-second check.
	person <- screenview.SessionState{Ended: true}
	time.Sleep(700 * time.Millisecond)
	check("two", 2)
	agent <- screenview.SessionState{Ended: true}
	time.Sleep(700 * time.Millisecond)
	check("one", 1)
	third <- screenview.SessionState{Ended: true}
	time.Sleep(500 * time.Millisecond)
}
