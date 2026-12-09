//go:build windows

package screenview

import (
	"encoding/json"
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestManualPrivacyScreenStaysOutOfCapture covers this PC's monitors with the
// privacy screen for about two seconds and checks that DeskFerry's capture
// still sees the desktop, not black. Set DESKFERRY_MANUAL_PRIVACY=1.
func TestManualPrivacyScreenStaysOutOfCapture(t *testing.T) {
	if os.Getenv("DESKFERRY_MANUAL_PRIVACY") == "" {
		t.Skip("set DESKFERRY_MANUAL_PRIVACY=1 to black out this PC's monitors briefly")
	}
	area := virtualScreen()
	brightness := func(frame *image.RGBA) float64 {
		var sum, count float64
		for i := 0; i < len(frame.Pix); i += 4 * 97 {
			sum += float64(frame.Pix[i]) + float64(frame.Pix[i+1]) + float64(frame.Pix[i+2])
			count += 3
		}
		return sum / count
	}
	before, err := captureAreaGDI(area)
	if err != nil {
		t.Fatal(err)
	}
	var screen privacyScreen
	if err := screen.Enable(); err != nil {
		t.Fatalf("enable: %v", err)
	}
	time.Sleep(700 * time.Millisecond)
	gdi, gdiErr := captureAreaGDI(area)
	var dxgiFrame *image.RGBA
	if capturer, err := newDXGICapturerFor(false, true); err == nil {
		frame := image.NewRGBA(image.Rect(0, 0, area.Dx(), area.Dy()))
		for attempt := 0; attempt < 10; attempt++ {
			if err := capturer.captureArea(frame, area, 200); err == nil {
				dxgiFrame = frame
				break
			}
		}
		capturer.Close()
	}
	// The black windows: covering, topmost and excluded from capture.
	procGetWindowDisplayAffinity := user32.NewProc("GetWindowDisplayAffinity")
	var found int
	var previous uintptr
	for {
		hwnd, _, _ := procPrivFindWindowExW.Call(0, previous, uintptr(unsafe.Pointer(privacyClassName)), 0)
		if hwnd == 0 {
			break
		}
		previous = hwnd
		found++
		var affinity uint32
		procGetWindowDisplayAffinity.Call(hwnd, uintptr(unsafe.Pointer(&affinity)))
		var rect loopRect
		procAppGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rect)))
		visible, _, _ := procAppIsWindowVisible.Call(hwnd)
		t.Logf("black window %#x rect %+v visible=%v affinity=%#x", hwnd, rect, visible != 0, affinity)
		if affinity != privWDAExcludeCapture || visible == 0 {
			t.Errorf("window %#x is not a visible capture-excluded window", hwnd)
		}
	}
	screen.Disable()
	if found != len(enumerateDisplays()) {
		t.Errorf("%d black windows for %d monitors", found, len(enumerateDisplays()))
	}
	t.Logf("brightness before %.1f, GDI with privacy %.1f (err %v)", brightness(before), brightness(gdi), gdiErr)
	if gdiErr != nil || brightness(gdi) < brightness(before)/2 {
		t.Errorf("GDI capture went dark under the privacy screen")
	}
	if dxgiFrame != nil {
		t.Logf("Desktop Duplication with privacy %.1f", brightness(dxgiFrame))
		if brightness(dxgiFrame) < brightness(before)/2 {
			t.Errorf("Desktop Duplication went dark under the privacy screen")
		}
	} else {
		t.Log("Desktop Duplication delivered no frame (the screen did not change); GDI was checked")
	}
	if screen.Active() {
		t.Error("still active after Disable")
	}
}

// TestPrivacyAudioRecordOwners checks the shared mute record: a session that
// ended without cleaning up (a dead helper) no longer keeps the speakers
// muted, a live one does until it lets go. The record lists no muted output,
// so no real speaker is touched.
func TestPrivacyAudioRecordOwners(t *testing.T) {
	t.Setenv("ProgramData", t.TempDir())
	if err := os.MkdirAll(filepath.Dir(privacyAudioPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(owners ...uint32) {
		data, _ := json.Marshal(privacyAudioRecord{Owners: owners})
		if err := os.WriteFile(privacyAudioPath(), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	exists := func() bool { _, err := os.Stat(privacyAudioPath()); return err == nil }

	write(4294967290) // no such process
	if err := RestorePrivacyAudio(); err != nil {
		t.Fatal(err)
	}
	if exists() {
		t.Fatal("a dead session still holds the speakers muted")
	}

	self := windows.GetCurrentProcessId()
	write(self)
	if err := RestorePrivacyAudio(); err != nil {
		t.Fatal(err)
	}
	if !exists() {
		t.Fatal("a live session lost its hold on the speakers")
	}
	if err := unmuteSpeakersFor(self); err != nil {
		t.Fatal(err)
	}
	if exists() {
		t.Fatal("the last session let go but the record stayed")
	}
}
