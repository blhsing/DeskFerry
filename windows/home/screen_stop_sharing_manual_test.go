//go:build windows

package homewindows

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
)

// TestManualStopSharingEndsSession views a saved destination that is this
// PC, takes control, and clicks Stop sharing on this PC's sharing banner
// through the session's own input (the banner runs as SYSTEM, so a
// click from this process would be refused). It checks that the session ends
// with the Work PC's "stopped sharing" notice, which makes viewers stop
// instead of reconnecting. Set DESKFERRY_MANUAL_STOP_DESTINATION to a
// destination for this PC.
func TestManualStopSharingEndsSession(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_STOP_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_STOP_DESTINATION to a destination for this PC")
	}
	user32 := syscall.NewLazyDLL("user32.dll")
	// Physical pixels, as the session's input uses them.
	user32.NewProc("SetProcessDpiAwarenessContext").Call(^uintptr(3)) // PER_MONITOR_AWARE_V2
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := selectDestinationConfig(&cfg, name); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn, _, err := dialRelayService(ctx, cfg, tunnel.ServiceScreen)
	if err != nil {
		t.Fatal(err)
	}
	client, err := screenview.StartLive(ctx, conn, screenview.LiveClientOptions{
		ScreenKey: cfg.screenKey(), Client: "viewer", Name: "DeskFerry stop check",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetControl(ctx, true, false); err != nil {
		t.Fatalf("take control: %v", err)
	}
	class, _ := syscall.UTF16PtrFromString("DeskFerryShareBanner")
	var hwnd uintptr
	for deadline := time.Now().Add(15 * time.Second); hwnd == 0 && time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		hwnd, _, _ = user32.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(class)), 0)
	}
	if hwnd == 0 {
		t.Fatal("no sharing banner on this PC")
	}
	time.Sleep(time.Second) // the banner settles in place
	var rect struct{ Left, Top, Right, Bottom int32 }
	user32.NewProc("GetWindowRect").Call(hwnd, uintptr(unsafe.Pointer(&rect)))
	dpi, _, _ := user32.NewProc("GetDpiForWindow").Call(hwnd)
	px := func(value int32) int32 { return value * int32(dpi) / 96 }
	// Taking control expands the banner. From its right edge: 8 px padding,
	// the 28 px minimize button, an 8 px gap, then Stop sharing; click 16 px
	// inside it.
	x := int(rect.Right - px(8) - px(28) - px(8) - px(16))
	y := int((rect.Top + rect.Bottom) / 2)
	t.Logf("banner %+v dpi %d; clicking Stop sharing at %d,%d", rect, dpi, x, y)
	if err := client.Input(ctx,
		screenview.InputEvent{T: "move", X: &x, Y: &y},
		screenview.InputEvent{T: "button", B: "left", Down: true},
		screenview.InputEvent{T: "button", B: "left", Down: false}); err != nil {
		t.Fatalf("click: %v", err)
	}
	select {
	case <-client.Done():
	case <-time.After(20 * time.Second):
		t.Fatal("the session did not end after clicking Stop sharing")
	}
	t.Logf("session ended: %v; ended by the Work PC: %v", client.Err(), screenview.EndedByWorkPC(client.Err()))
	if !screenview.EndedByWorkPC(client.Err()) {
		t.Fatal("the session ended without the Work PC's stopped-sharing notice, so viewers would reconnect")
	}
}
