//go:build windows

package screenview

import (
	"fmt"
	"image"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unsafe"
)

func TestDevModeSize(t *testing.T) {
	if size := unsafe.Sizeof(devMode{}); size != 220 {
		t.Fatalf("DEVMODEW is %d bytes, want 220", size)
	}
	if size := unsafe.Sizeof(windowPlacement{}); size != 44 {
		t.Fatalf("WINDOWPLACEMENT is %d bytes, want 44", size)
	}
}

// TestManualGatherWindows opens Notepad windows of its own on the second
// monitor (one too large for the first, one maximized, one minimized) and
// gathers only those on the main monitor. Set DESKFERRY_MANUAL_GATHER=1.
func TestManualGatherWindows(t *testing.T) {
	if os.Getenv("DESKFERRY_MANUAL_GATHER") == "" {
		t.Skip("set DESKFERRY_MANUAL_GATHER=1 to open and move Notepad windows on this PC")
	}
	enablePhysicalDesktopCoordinates()
	displays := enumerateDisplays()
	if len(displays) < 2 {
		t.Skip("needs two monitors")
	}
	target, _ := monitorByID(displays[0].ID)
	other, _ := monitorByID(displays[1].ID)
	open := func(name string) appWindow {
		process := exec.Command(os.Getenv("SystemRoot") + `\System32\notepad.exe`)
		if err := process.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = process.Process.Kill(); _ = process.Wait() })
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			for _, window := range listAppWindows() {
				if window.info.PID == uint32(process.Process.Pid) {
					return window
				}
			}
		}
		t.Fatalf("%s: Notepad did not open", name)
		return appWindow{}
	}
	place := func(window appWindow, rect image.Rectangle) {
		procArrShowWindowAsync.Call(window.hwnd, arrSWShowNoActivate)
		setWindowRect(window.hwnd, rect, false)
	}
	work := other.work()
	normal, large, maximized, minimized := open("normal"), open("large"), open("maximized"), open("minimized")
	corner := image.Rect(work.Max.X-700, work.Max.Y-500, work.Max.X, work.Max.Y)
	place(normal, corner)
	place(large, image.Rect(work.Min.X-40, work.Min.Y, work.Max.X+200, work.Max.Y+200))
	place(maximized, corner)
	place(minimized, corner)
	time.Sleep(300 * time.Millisecond)
	procArrShowWindowAsync.Call(maximized.hwnd, arrSWMaximize)
	procArrShowWindowAsync.Call(minimized.hwnd, 6)
	time.Sleep(600 * time.Millisecond)
	windows := []appWindow{normal, large, maximized, minimized}
	for _, window := range windows {
		if at, _ := windowMonitor(window.hwnd); at.id() != other.id() {
			t.Fatalf("a window did not start on %s", other.id())
		}
	}
	started := time.Now()
	result := gatherWindows(windows, target, GatherResult{Display: target.id()})
	t.Logf("%+v in %s", result, time.Since(started).Round(time.Millisecond))
	if result.Moved != 4 || result.Failed != 0 {
		t.Errorf("moved %d, failed %d", result.Moved, result.Failed)
	}
	seen := func(window appWindow) image.Rectangle {
		rect := windowRect(window.hwnd)
		l, top, r, b := frameInsets(window.hwnd, rect)
		return image.Rect(rect.Min.X+l, rect.Min.Y+top, rect.Max.X-r, rect.Max.Y-b)
	}
	if rect := seen(normal); !rect.In(target.work()) || target.work().Max.X-rect.Max.X > 16 {
		t.Errorf("normal window at %v, want in the right corner of %v", rect, target.work())
	}
	if rect := seen(large); !rect.In(target.work()) {
		t.Errorf("large window at %v, not inside %v", rect, target.work())
	}
	placement := windowPlacement{Length: 44}
	procArrGetWindowPlacement.Call(maximized.hwnd, uintptr(unsafe.Pointer(&placement)))
	if placement.ShowCmd != arrSWMaximize {
		t.Errorf("maximized window shows as %d", placement.ShowCmd)
	}
	if !isIconicWindow(minimized.hwnd) {
		t.Error("minimized window did not stay minimized")
	}
	procArrShowWindowAsync.Call(minimized.hwnd, 9)
	time.Sleep(400 * time.Millisecond)
	if at, _ := windowMonitor(minimized.hwnd); at.id() != target.id() {
		t.Errorf("the minimized window opened on %s", at.id())
	}
}

// TestManualMatchDisplay changes the second monitor's resolution for a
// moment, restores it, then checks that a helper that is killed while the
// resolution is changed does not leave it changed. Set
// DESKFERRY_MANUAL_MATCH to a resolution such as 1680x1050.
func TestManualMatchDisplay(t *testing.T) {
	wanted := os.Getenv("DESKFERRY_MANUAL_MATCH")
	if wanted == "" {
		t.Skip("set DESKFERRY_MANUAL_MATCH=1680x1050 to change this PC's second monitor")
	}
	var width, height int
	if _, err := fmt.Sscanf(wanted, "%dx%d", &width, &height); err != nil {
		t.Fatal(err)
	}
	enablePhysicalDesktopCoordinates()
	displays := enumerateDisplays()
	display := displays[len(displays)-1]
	size := func() string {
		mode, _ := displaySettings(display.ID, enumCurrentSettings)
		return fmt.Sprintf("%dx%d@%d", mode.PelsWidth, mode.PelsHeight, mode.DisplayFrequency)
	}
	host := &liveHost{}
	targets := []DisplayTarget{{Display: display.ID, Width: width, Height: height}}
	if os.Getenv("DESKFERRY_MANUAL_MATCH_CHILD") != "" {
		matches, err := host.MatchDisplays(targets)
		fmt.Printf("child %+v %v\n", matches, err)
		time.Sleep(30 * time.Second) // killed here
		return
	}
	before := size()
	registry, _ := displaySettings(display.ID, enumRegistrySettings)
	t.Logf("%s is %s, saved as %dx%d; %d modes", display.ID, before, registry.PelsWidth, registry.PelsHeight, len(displayModes(display.ID)))
	t.Cleanup(func() {
		if size() != before {
			_ = resetDisplayMode(display.ID)
		}
	})
	matches, err := host.MatchDisplays(targets)
	t.Logf("matched %+v %v: now %s", matches, err, size())
	if err != nil || matches[0].Width != width || matches[0].Height != height {
		t.Error("the resolution did not change as asked")
	}
	if _, err := (&liveHost{}).MatchDisplays(targets); err == nil || !strings.Contains(err.Error(), "in_use") {
		t.Errorf("a second viewer could match too: %v", err)
	}
	if err := host.RestoreDisplays(); err != nil || size() != before {
		t.Errorf("restored to %s, want %s: %v", size(), before, err)
	}
	child := exec.Command(os.Args[0], "-test.run=TestManualMatchDisplay", "-test.v")
	child.Env = append(os.Environ(), "DESKFERRY_MANUAL_MATCH_CHILD=1")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline) && size() == before; {
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("child changed it to %s", size())
	_ = child.Process.Kill()
	_ = child.Wait()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && size() != before; {
		time.Sleep(50 * time.Millisecond)
	}
	if size() != before {
		t.Errorf("a killed helper left the monitor at %s, want %s", size(), before)
	} else {
		t.Log("Windows restored the resolution of a killed helper")
	}
}
