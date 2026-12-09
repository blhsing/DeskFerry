//go:build windows

package screenview

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procAppEnumWindows           = user32.NewProc("EnumWindows")
	procAppIsWindowVisible       = user32.NewProc("IsWindowVisible")
	procAppIsWindow              = user32.NewProc("IsWindow")
	procAppIsIconic              = user32.NewProc("IsIconic")
	procAppGetWindowTextW        = user32.NewProc("GetWindowTextW")
	procAppGetWindowLongW        = user32.NewProc("GetWindowLongW")
	procAppGetWindowRect         = user32.NewProc("GetWindowRect")
	procAppGetWindowThreadPID    = user32.NewProc("GetWindowThreadProcessId")
	procAppGetForegroundWindow   = user32.NewProc("GetForegroundWindow")
	procAppSetForegroundWindow   = user32.NewProc("SetForegroundWindow")
	procAppBringWindowToTop      = user32.NewProc("BringWindowToTop")
	procAppShowWindow            = user32.NewProc("ShowWindow")
	procAppPostMessageW          = user32.NewProc("PostMessageW")
	procAppKeybdEvent            = user32.NewProc("keybd_event")
	procAppAttachThreadInput     = user32.NewProc("AttachThreadInput")
	procAppGetCurrentThreadID    = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetCurrentThreadId")
	procAppDwmGetWindowAttribute = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmGetWindowAttribute")
	appEnumMu                    sync.Mutex
	appEnumFound                 []uintptr
	appEnumCallback              = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		appEnumFound = append(appEnumFound, hwnd)
		return 1
	})
)

const (
	appGWLExStyle    = -20
	appWSExTool      = 0x80
	appWSExAppWindow = 0x40000
	appSWRestore     = 9
	appWMClose       = 0x10
	appVKMenu        = 0x12
	appKeyUp         = 0x2
	appDWMCloaked    = 14
)

// appWindow is a top-level window with its virtual-screen rectangle.
type appWindow struct {
	hwnd uintptr
	info WindowInfo
}

// listAppWindows lists the windows a person can switch to, front first, the
// way Alt+Tab shows them: visible, not cloaked, titled, not tool windows.
func listAppWindows() []appWindow {
	appEnumMu.Lock()
	appEnumFound = nil
	procAppEnumWindows.Call(appEnumCallback, 0)
	found := appEnumFound
	appEnumFound = nil
	appEnumMu.Unlock()
	foreground, _, _ := procAppGetForegroundWindow.Call()
	names := map[uint32]string{}
	var list []appWindow
	for _, hwnd := range found {
		if visible, _, _ := procAppIsWindowVisible.Call(hwnd); visible == 0 {
			continue
		}
		var cloaked uint32
		if hr, _, _ := procAppDwmGetWindowAttribute.Call(hwnd, appDWMCloaked, uintptr(unsafe.Pointer(&cloaked)), 4); hr == 0 && cloaked != 0 {
			continue
		}
		style, _, _ := procAppGetWindowLongW.Call(hwnd, uintptr(int32ToUintptrApp(appGWLExStyle)))
		if style&appWSExTool != 0 && style&appWSExAppWindow == 0 {
			continue
		}
		title := appWindowTitle(hwnd)
		if strings.TrimSpace(title) == "" {
			continue
		}
		var pid uint32
		procAppGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		name, ok := names[pid]
		if !ok {
			name = processName(pid)
			names[pid] = name
		}
		var rect loopRect
		procAppGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rect)))
		iconic, _, _ := procAppIsIconic.Call(hwnd)
		list = append(list, appWindow{hwnd: hwnd, info: WindowInfo{
			ID: fmt.Sprintf("0x%X", hwnd), Title: title, App: name, PID: pid,
			Rect:      [4]int{int(rect.Left), int(rect.Top), int(rect.Right - rect.Left), int(rect.Bottom - rect.Top)},
			Minimized: iconic != 0, Foreground: hwnd == foreground,
		}})
	}
	return list
}

func int32ToUintptrApp(value int32) uintptr { return uintptr(value) }

func appWindowTitle(hwnd uintptr) string {
	buffer := make([]uint16, 512)
	n, _, _ := procAppGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	return windows.UTF16ToString(buffer[:n])
}

// processName returns the file name of a process's program, such as
// "claude.exe".
func processName(pid uint32) string {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(handle)
	buffer := make([]uint16, windows.MAX_PATH)
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size); err != nil {
		return ""
	}
	return strings.ToLower(filepath.Base(windows.UTF16ToString(buffer[:size])))
}

// matchWindow picks the window named by query among list (front first): a
// window id ("0x1A2B"), else a window of the app named query (with or
// without ".exe"), else the first whose title contains query.
func matchWindow(list []WindowInfo, query string) (int, bool) {
	query = strings.TrimSpace(query)
	if query == "" {
		return 0, false
	}
	if strings.HasPrefix(strings.ToLower(query), "0x") {
		for index, window := range list {
			if strings.EqualFold(window.ID, query) {
				return index, true
			}
		}
		return 0, false
	}
	app := strings.ToLower(strings.TrimSuffix(strings.ToLower(query), ".exe"))
	for index, window := range list {
		if strings.TrimSuffix(window.App, ".exe") == app {
			return index, true
		}
	}
	for index, window := range list {
		if strings.Contains(strings.ToLower(window.Title), strings.ToLower(query)) {
			return index, true
		}
	}
	return 0, false
}

// findWindow returns the handle of the window named by query. A window id
// may also name a window not in the switch list, such as a dialog.
func findWindow(query string) (uintptr, error) {
	list := listAppWindows()
	infos := make([]WindowInfo, len(list))
	for index, window := range list {
		infos[index] = window.info
	}
	if index, ok := matchWindow(infos, query); ok {
		return list[index].hwnd, nil
	}
	if trimmed := strings.TrimSpace(query); strings.HasPrefix(strings.ToLower(trimmed), "0x") {
		if value, err := strconv.ParseUint(trimmed[2:], 16, 64); err == nil {
			if ok, _, _ := procAppIsWindow.Call(uintptr(value)); ok != 0 {
				return uintptr(value), nil
			}
		}
	}
	return 0, commandError("not_found", "no window matches %q; call list_windows", query)
}

// windowInfo describes one window.
func windowInfo(hwnd uintptr) WindowInfo {
	for _, window := range listAppWindows() {
		if window.hwnd == hwnd {
			return window.info
		}
	}
	var pid uint32
	procAppGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	var rect loopRect
	procAppGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rect)))
	return WindowInfo{ID: fmt.Sprintf("0x%X", hwnd), Title: appWindowTitle(hwnd), App: processName(pid), PID: pid,
		Rect: [4]int{int(rect.Left), int(rect.Top), int(rect.Right - rect.Left), int(rect.Bottom - rect.Top)}}
}

// activateAppWindow restores a window and brings it to the front. Windows
// lets a background program take the foreground only right after input, so
// it taps Alt first, as the person's own keyboard would.
func activateAppWindow(hwnd uintptr) error {
	if iconic, _, _ := procAppIsIconic.Call(hwnd); iconic != 0 {
		procAppShowWindow.Call(hwnd, appSWRestore)
	}
	procAppKeybdEvent.Call(appVKMenu, 0, 0, 0)
	procAppKeybdEvent.Call(appVKMenu, 0, appKeyUp, 0)
	// Sharing the foreground window's input state also lifts the lock.
	if foreground, _, _ := procAppGetForegroundWindow.Call(); foreground != 0 && foreground != hwnd {
		foregroundThread, _, _ := procAppGetWindowThreadPID.Call(foreground, 0)
		current, _, _ := procAppGetCurrentThreadID.Call()
		if foregroundThread != 0 && foregroundThread != current {
			if attached, _, _ := procAppAttachThreadInput.Call(current, foregroundThread, 1); attached != 0 {
				defer procAppAttachThreadInput.Call(current, foregroundThread, 0)
			}
		}
	}
	procAppSetForegroundWindow.Call(hwnd)
	procAppBringWindowToTop.Call(hwnd)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if foreground, _, _ := procAppGetForegroundWindow.Call(); foreground == hwnd {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
		procAppSetForegroundWindow.Call(hwnd)
	}
	return commandError("failed", "Windows did not let the window come to the front")
}

// closeAppWindow asks a window to close, as its close button does.
func closeAppWindow(hwnd uintptr) {
	procAppPostMessageW.Call(hwnd, appWMClose, 0, 0)
}
