//go:build windows

package screenview

import (
	"errors"
	"image"
	"log"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procArrMonitorFromWindow      = user32.NewProc("MonitorFromWindow")
	procArrGetWindowPlacement     = user32.NewProc("GetWindowPlacement")
	procArrSetWindowPlacement     = user32.NewProc("SetWindowPlacement")
	procArrSetWindowPos           = user32.NewProc("SetWindowPos")
	procArrShowWindowAsync        = user32.NewProc("ShowWindowAsync")
	procArrIsHungAppWindow        = user32.NewProc("IsHungAppWindow")
	procArrEnumDisplaySettingsExW = user32.NewProc("EnumDisplaySettingsExW")
	procArrChangeDisplaySettingsW = user32.NewProc("ChangeDisplaySettingsExW")
)

const (
	arrGWLStyle            = -16
	arrWSThickFrame        = 0x00040000
	arrWSCaption           = 0x00C00000
	arrSWShowMinimized     = 2
	arrSWMaximize          = 3
	arrSWShowNoActivate    = 4
	arrSWShowMinNoActive   = 7
	arrWPFAsync            = 4
	arrSWPNoSize           = 0x0001
	arrSWPNoActivate       = 0x0010
	arrSWPAsync            = 0x4000
	arrMonitorNearest      = 2
	arrDWMExtendedFrame    = 9
	arrSettle              = 350 * time.Millisecond
	displayMatchMutex      = `Local\DeskFerryDisplayMatch`
	enumCurrentSettings    = ^uintptr(0) // -1
	enumRegistrySettings   = ^uintptr(1) // -2
	cdsFullscreen          = 0x00000004
	cdsTest                = 0x00000002
	dmBitsPerPel           = 0x00040000
	dmPelsWidth            = 0x00080000
	dmPelsHeight           = 0x00100000
	dmDisplayFrequency     = 0x00400000
	dispChangeSuccessful   = 0
	displayFlagsInterlaced = 0x2
)

// windowPlacement is the Win32 WINDOWPLACEMENT structure.
type windowPlacement struct {
	Length, Flags, ShowCmd uint32
	MinPosition            struct{ X, Y int32 }
	MaxPosition            struct{ X, Y int32 }
	Normal                 loopRect
}

// windowMonitor describes the monitor a window is on; for a minimized
// window, the one it was on before.
func windowMonitor(hwnd uintptr) (monitorInfoEx, bool) {
	info := monitorInfoEx{Size: uint32(unsafe.Sizeof(monitorInfoEx{}))}
	monitor, _, _ := procArrMonitorFromWindow.Call(hwnd, arrMonitorNearest)
	if monitor == 0 {
		return info, false
	}
	ok, _, _ := procGetMonitorInfoW.Call(monitor, uintptr(unsafe.Pointer(&info)))
	return info, ok != 0
}

func (m monitorInfoEx) id() string { return windows.UTF16ToString(m.Device[:]) }

func (m monitorInfoEx) bounds() image.Rectangle {
	return image.Rect(int(m.Monitor.Left), int(m.Monitor.Top), int(m.Monitor.Right), int(m.Monitor.Bottom))
}

func (m monitorInfoEx) work() image.Rectangle {
	return image.Rect(int(m.Work.Left), int(m.Work.Top), int(m.Work.Right), int(m.Work.Bottom))
}

// monitorByID finds a monitor by its device name.
func monitorByID(id string) (monitorInfoEx, bool) {
	for _, display := range enumerateDisplays() {
		if !strings.EqualFold(display.ID, id) {
			continue
		}
		// The callback of enumerateDisplays keeps no handles; the point in
		// the middle of the monitor finds it again.
		point := uintptr(uint32(int32(display.X+display.Width/2))) | uintptr(uint32(int32(display.Y+display.Height/2)))<<32
		monitor, _, _ := user32.NewProc("MonitorFromPoint").Call(point, arrMonitorNearest)
		info := monitorInfoEx{Size: uint32(unsafe.Sizeof(monitorInfoEx{}))}
		if ok, _, _ := procGetMonitorInfoW.Call(monitor, uintptr(unsafe.Pointer(&info))); ok != 0 {
			return info, true
		}
	}
	return monitorInfoEx{}, false
}

func windowRect(hwnd uintptr) image.Rectangle {
	var rect loopRect
	procAppGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rect)))
	return rect.image()
}

// frameInsets is how far a window's rectangle reaches past what is drawn of
// it: Windows gives resizable windows invisible borders.
func frameInsets(hwnd uintptr, rect image.Rectangle) (left, top, right, bottom int) {
	var visible loopRect
	if hr, _, _ := procAppDwmGetWindowAttribute.Call(hwnd, arrDWMExtendedFrame, uintptr(unsafe.Pointer(&visible)), unsafe.Sizeof(visible)); hr != 0 {
		return 0, 0, 0, 0
	}
	seen := visible.image()
	inset := func(value int) int { return min(max(value, 0), 32) }
	return inset(seen.Min.X - rect.Min.X), inset(seen.Min.Y - rect.Min.Y), inset(rect.Max.X - seen.Max.X), inset(rect.Max.Y - seen.Max.Y)
}

func isIconicWindow(hwnd uintptr) bool {
	iconic, _, _ := procAppIsIconic.Call(hwnd)
	return iconic != 0
}

// moveWindowTo places a window that is neither minimized nor maximized so
// that what is drawn of it fits to's work area.
func moveWindowTo(hwnd uintptr, from, to monitorInfoEx) {
	rect := windowRect(hwnd)
	style, _, _ := procAppGetWindowLongW.Call(hwnd, int32ToUintptrApp(arrGWLStyle))
	if style&arrWSCaption != arrWSCaption && rect == from.bounds() {
		// A borderless full-screen window fills the new monitor.
		setWindowRect(hwnd, to.bounds(), false)
		return
	}
	left, top, right, bottom := frameInsets(hwnd, rect)
	seen := image.Rect(rect.Min.X+left, rect.Min.Y+top, rect.Max.X-right, rect.Max.Y-bottom)
	resizable := style&arrWSThickFrame != 0
	place := fitWindowRect(seen, from.work(), to.work(), resizable)
	setWindowRect(hwnd, image.Rect(place.Min.X-left, place.Min.Y-top, place.Max.X+right, place.Max.Y+bottom), !resizable || place.Size() == seen.Size())
}

// setWindowRect moves a window to the front of the others without
// activating it, and without waiting for its program.
func setWindowRect(hwnd uintptr, rect image.Rectangle, keepSize bool) {
	flags := uintptr(arrSWPNoActivate | arrSWPAsync)
	if keepSize {
		flags |= arrSWPNoSize
	}
	procArrSetWindowPos.Call(hwnd, 0, uintptr(rect.Min.X), uintptr(rect.Min.Y), uintptr(rect.Dx()), uintptr(rect.Dy()), flags)
}

// GatherWindows moves every window on another monitor to display, shrinking
// those too large for it. Maximized windows are maximized there, minimized
// ones stay minimized and open there.
func (h *liveHost) GatherWindows(display string) (GatherResult, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if desktop := inputDesktopName(); desktop != "" && !strings.EqualFold(desktop, "Default") {
		return GatherResult{}, commandError("not_available", "the Work PC shows its %q desktop (a screen saver, the lock or sign-in screen)", desktop)
	}
	target, ok := monitorByID(display)
	if !ok {
		return GatherResult{}, commandError("not_found", "this Work PC has no monitor %q", display)
	}
	result := GatherResult{Display: target.id()}
	return gatherWindows(listAppWindows(), target, result), nil
}

// gatherWindows moves the windows of list, which is front first, that are on
// another monitor than target.
func gatherWindows(list []appWindow, target monitorInfoEx, result GatherResult) GatherResult {
	type moving struct {
		hwnd      uintptr
		maximized bool
	}
	foreground, _, _ := procAppGetForegroundWindow.Call()
	var moved []moving
	// Back to front, so that the moved windows keep their order.
	for index := len(list) - 1; index >= 0; index-- {
		hwnd := list[index].hwnd
		from, ok := windowMonitor(hwnd)
		if !ok || strings.EqualFold(from.id(), target.id()) {
			continue
		}
		if hung, _, _ := procArrIsHungAppWindow.Call(hwnd); hung != 0 {
			result.Failed++
			continue
		}
		placement := windowPlacement{Length: uint32(unsafe.Sizeof(windowPlacement{}))}
		if ok, _, _ := procArrGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&placement))); ok == 0 {
			result.Failed++
			continue
		}
		style, _, _ := procAppGetWindowLongW.Call(hwnd, int32ToUintptrApp(arrGWLStyle))
		normal := fitWindowRect(placement.Normal.image(), from.work(), target.work(), style&arrWSThickFrame != 0)
		switch {
		case isIconicWindow(hwnd) || placement.ShowCmd == arrSWShowMinimized:
			placement.Normal = loopRect{int32(normal.Min.X), int32(normal.Min.Y), int32(normal.Max.X), int32(normal.Max.Y)}
			placement.ShowCmd = arrSWShowMinNoActive
			placement.Flags |= arrWPFAsync
			procArrSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&placement)))
		case placement.ShowCmd == arrSWMaximize:
			procArrShowWindowAsync.Call(hwnd, arrSWShowNoActivate)
			setWindowRect(hwnd, normal, false)
			procArrShowWindowAsync.Call(hwnd, arrSWMaximize)
		default:
			moveWindowTo(hwnd, from, target)
		}
		moved = append(moved, moving{hwnd, placement.ShowCmd == arrSWMaximize})
	}
	if len(moved) == 0 {
		return result
	}
	// Programs resize themselves for the new monitor's scaling: fit those
	// that no longer do once more.
	time.Sleep(arrSettle)
	refitted := false
	for _, window := range moved {
		if window.maximized || isIconicWindow(window.hwnd) {
			continue
		}
		at, ok := windowMonitor(window.hwnd)
		if !ok {
			continue
		}
		rect := windowRect(window.hwnd)
		left, top, right, bottom := frameInsets(window.hwnd, rect)
		seen := image.Rect(rect.Min.X+left, rect.Min.Y+top, rect.Max.X-right, rect.Max.Y-bottom)
		if !seen.In(target.work()) && rect != target.bounds() {
			moveWindowTo(window.hwnd, at, target)
			refitted = true
		}
	}
	if refitted {
		time.Sleep(arrSettle)
	}
	for _, window := range moved {
		if at, ok := windowMonitor(window.hwnd); ok && strings.EqualFold(at.id(), target.id()) {
			result.Moved++
		} else {
			result.Failed++
		}
	}
	// Maximizing activates windows: give the front back to the one that had it.
	if now, _, _ := procAppGetForegroundWindow.Call(); foreground != 0 && now != foreground {
		_ = activateAppWindow(foreground)
	}
	return result
}

// devMode is the Win32 DEVMODEW structure for displays.
type devMode struct {
	DeviceName                                  [32]uint16
	SpecVersion, DriverVersion, Size, Extra     uint16
	Fields                                      uint32
	PositionX, PositionY                        int32
	Orientation, FixedOutput                    uint32
	Color, Duplex, YResolution, TTOption        int16
	Collate                                     int16
	FormName                                    [32]uint16
	LogPixels                                   uint16
	BitsPerPel, PelsWidth, PelsHeight           uint32
	DisplayFlags, DisplayFrequency              uint32
	ICMMethod, ICMIntent, MediaType, DitherType uint32
	Reserved1, Reserved2                        uint32
	PanningWidth, PanningHeight                 uint32
}

func (m devMode) mode() displayMode {
	return displayMode{Width: int(m.PelsWidth), Height: int(m.PelsHeight), Frequency: int(m.DisplayFrequency), BitsPerPixel: int(m.BitsPerPel)}
}

func displaySettings(display string, index uintptr) (devMode, bool) {
	name, err := syscall.UTF16PtrFromString(display)
	if err != nil {
		return devMode{}, false
	}
	mode := devMode{Size: uint16(unsafe.Sizeof(devMode{}))}
	ok, _, _ := procArrEnumDisplaySettingsExW.Call(uintptr(unsafe.Pointer(name)), index, uintptr(unsafe.Pointer(&mode)), 0)
	return mode, ok != 0
}

// displayModes lists the resolutions a monitor and its graphics driver offer.
func displayModes(display string) []displayMode {
	var modes []displayMode
	for index := uintptr(0); index < 10_000; index++ {
		mode, ok := displaySettings(display, index)
		if !ok {
			break
		}
		if mode.DisplayFlags&displayFlagsInterlaced == 0 {
			modes = append(modes, mode.mode())
		}
	}
	return modes
}

// setDisplayMode changes a monitor's resolution without saving it as its
// setting; Windows takes a change made this way back when this process ends.
func setDisplayMode(display string, mode displayMode) error {
	settings := devMode{
		Size: uint16(unsafe.Sizeof(devMode{})), Fields: dmPelsWidth | dmPelsHeight | dmBitsPerPel | dmDisplayFrequency,
		PelsWidth: uint32(mode.Width), PelsHeight: uint32(mode.Height), BitsPerPel: uint32(mode.BitsPerPixel), DisplayFrequency: uint32(mode.Frequency),
	}
	if err := changeDisplay(display, &settings, cdsTest); err != nil {
		return err
	}
	return changeDisplay(display, &settings, cdsFullscreen)
}

// resetDisplayMode gives a monitor the resolution saved as its setting.
func resetDisplayMode(display string) error { return changeDisplay(display, nil, 0) }

func changeDisplay(display string, settings *devMode, flags uintptr) error {
	name, err := syscall.UTF16PtrFromString(display)
	if err != nil {
		return err
	}
	result, _, _ := procArrChangeDisplaySettingsW.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(settings)), 0, flags, 0)
	switch code := int32(result); code {
	case dispChangeSuccessful:
		return nil
	case 1:
		return errors.New("Windows needs a restart for that resolution")
	case -2:
		return errors.New("the monitor or its graphics driver refused that resolution")
	default:
		return errors.New("Windows could not change the resolution (error " + itoa(int(code)) + ")")
	}
}

// MatchDisplays changes the monitors in targets to the resolutions asked
// for, or the nearest they offer, and gives the others it changed before
// their own back. One session at a time may do so.
func (h *liveHost) MatchDisplays(targets []DisplayTarget) ([]DisplayMatch, error) {
	h.matchMu.Lock()
	defer h.matchMu.Unlock()
	if len(targets) == 0 {
		return []DisplayMatch{}, h.restoreDisplaysLocked()
	}
	if h.matchLock == 0 {
		name, _ := syscall.UTF16PtrFromString(displayMatchMutex)
		lock, err := windows.CreateMutex(nil, false, name)
		if lock != 0 && errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			_ = windows.CloseHandle(lock)
			return nil, commandError("in_use", "another viewer has matched this Work PC's resolution")
		}
		if lock == 0 {
			return nil, commandError("failed", "%v", err)
		}
		h.matchLock = lock
	}
	if h.matched == nil {
		h.matched = map[string]bool{}
	}
	wanted := map[string]bool{}
	var matches []DisplayMatch
	for _, target := range targets {
		var id string
		for _, display := range enumerateDisplays() {
			if strings.EqualFold(display.ID, target.Display) {
				id = display.ID
			}
		}
		if id == "" || target.Width <= 0 || target.Height <= 0 {
			matches = append(matches, DisplayMatch{Display: target.Display, Match: MatchFailed, Error: "no such monitor"})
			continue
		}
		current, _ := displaySettings(id, enumCurrentSettings)
		own := current
		if h.matched[id] {
			own, _ = displaySettings(id, enumRegistrySettings)
		}
		mode, how := chooseDisplayMode(displayModes(id), own.mode(), target.Width, target.Height)
		match := DisplayMatch{Display: id, Match: how}
		if how != MatchNone && (mode.Width != own.mode().Width || mode.Height != own.mode().Height) {
			wanted[id] = true
			if mode != current.mode() {
				if err := setDisplayMode(id, mode); err != nil {
					match.Match, match.Error = MatchFailed, err.Error()
					wanted[id] = h.matched[id]
				}
			}
			if wanted[id] {
				h.matched[id] = true
			}
		}
		matches = append(matches, match)
	}
	for id := range h.matched {
		if !wanted[id] {
			if err := resetDisplayMode(id); err != nil {
				log.Printf("match resolution: could not restore %s: %v", id, err)
			}
			delete(h.matched, id)
		}
	}
	for index := range matches {
		if settings, ok := displaySettings(matches[index].Display, enumCurrentSettings); ok {
			matches[index].Width, matches[index].Height = int(settings.PelsWidth), int(settings.PelsHeight)
		}
	}
	if len(h.matched) == 0 {
		h.releaseMatchLock()
	}
	return matches, nil
}

// RestoreDisplays gives every monitor MatchDisplays changed its own
// resolution back.
func (h *liveHost) RestoreDisplays() error {
	h.matchMu.Lock()
	defer h.matchMu.Unlock()
	return h.restoreDisplaysLocked()
}

func (h *liveHost) restoreDisplaysLocked() error {
	var failed error
	for id := range h.matched {
		if err := resetDisplayMode(id); err != nil {
			failed = commandError("failed", "restore %s: %v", id, err)
			continue
		}
		delete(h.matched, id)
	}
	if len(h.matched) == 0 {
		h.releaseMatchLock()
	}
	return failed
}

func (h *liveHost) releaseMatchLock() {
	if h.matchLock != 0 {
		_ = windows.CloseHandle(h.matchLock)
		h.matchLock = 0
	}
}
