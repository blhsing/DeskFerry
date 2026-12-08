//go:build windows

package screenview

import (
	"unsafe"
)

var (
	procGetGUIThreadInfo         = user32.NewProc("GetGUIThreadInfo")
	procGetForegroundWindowCaret = user32.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessID = user32.NewProc("GetWindowThreadProcessId")
	procClientToScreen           = user32.NewProc("ClientToScreen")
)

type guiThreadInfo struct {
	Size      uint32
	Flags     uint32
	Active    uintptr
	Focus     uintptr
	Capture   uintptr
	MenuOwner uintptr
	MoveSize  uintptr
	Caret     uintptr
	Rect      struct{ Left, Top, Right, Bottom int32 }
}

// Caret returns the text cursor's rectangle in frame pixels of the shared
// area, and where it came from: "win32" (the foreground program's caret),
// "uia" (UI Automation, for programs that draw their own), or "focus" (only
// the focused control is known). ok is false when there is no focus.
func (h *liveHost) Caret() (rect [4]int, source string, ok bool, err error) {
	h.worker.do(func() {
		h.worker.follow(false)
		rect, ok = win32Caret()
	})
	source = "win32"
	if !ok {
		nodes, uiaErr := runUIAutomation("caret", Command{Scope: "focused"})
		if uiaErr != nil {
			return rect, "", false, uiaErr
		}
		if len(nodes) == 0 {
			return rect, "", false, nil
		}
		rect, source, ok = nodes[0].Rect, nodes[0].Name, true
	}
	origin := currentSharedOrigin()
	rect[0] -= origin.X
	rect[1] -= origin.Y
	return rect, source, ok, nil
}

// win32Caret reads the foreground thread's system caret, in virtual-screen
// pixels.
func win32Caret() ([4]int, bool) {
	foreground, _, _ := procGetForegroundWindowCaret.Call()
	if foreground == 0 {
		return [4]int{}, false
	}
	thread, _, _ := procGetWindowThreadProcessID.Call(foreground, 0)
	info := guiThreadInfo{Size: uint32(unsafe.Sizeof(guiThreadInfo{}))}
	if ok, _, _ := procGetGUIThreadInfo.Call(thread, uintptr(unsafe.Pointer(&info))); ok == 0 || info.Caret == 0 {
		return [4]int{}, false
	}
	if info.Rect.Bottom <= info.Rect.Top {
		return [4]int{}, false
	}
	topLeft := struct{ X, Y int32 }{info.Rect.Left, info.Rect.Top}
	bottomRight := struct{ X, Y int32 }{info.Rect.Right, info.Rect.Bottom}
	procClientToScreen.Call(info.Caret, uintptr(unsafe.Pointer(&topLeft)))
	procClientToScreen.Call(info.Caret, uintptr(unsafe.Pointer(&bottomRight)))
	return [4]int{int(topLeft.X), int(topLeft.Y), max(1, int(bottomRight.X-topLeft.X)), int(bottomRight.Y - topLeft.Y)}, true
}
