//go:build windows

package homewindows

import (
	"strings"
	"syscall"
	"unsafe"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"

	"deskferry/internal/screenview"
)

// A viewer window tags itself with the computer name of the Work PC it shows,
// so the capture helper on this PC can black out its picture when that PC
// views this one back; otherwise each would show the other endlessly.

var (
	procLoopSetPropW     = user32ScreenViewer.NewProc("SetPropW")
	procLoopGetPropW     = user32ScreenViewer.NewProc("GetPropW")
	procLoopRemovePropW  = user32ScreenViewer.NewProc("RemovePropW")
	procGlobalAddAtomW   = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalAddAtomW")
	procGlobalDeleteAtom = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalDeleteAtom")
	loopTagOf, _         = syscall.UTF16PtrFromString(screenview.ViewerTagOf)
	loopTagCanvas, _     = syscall.UTF16PtrFromString(screenview.ViewerTagCanvas)
)

// tagViewerWindow tags top as showing host, its picture drawn in canvas; an
// empty host removes the tag (which a window must lose before it closes).
func tagViewerWindow(top, canvas win.HWND, host string) {
	if top == 0 {
		return
	}
	old, _, _ := procLoopGetPropW.Call(uintptr(top), uintptr(unsafe.Pointer(loopTagOf)))
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		procLoopRemovePropW.Call(uintptr(top), uintptr(unsafe.Pointer(loopTagOf)))
		procLoopRemovePropW.Call(uintptr(top), uintptr(unsafe.Pointer(loopTagCanvas)))
		if old != 0 {
			procGlobalDeleteAtom.Call(old)
		}
		return
	}
	name, err := syscall.UTF16PtrFromString(host)
	if err != nil {
		return
	}
	atom, _, _ := procGlobalAddAtomW.Call(uintptr(unsafe.Pointer(name)))
	if atom == 0 {
		return
	}
	procLoopSetPropW.Call(uintptr(top), uintptr(unsafe.Pointer(loopTagOf)), atom)
	procLoopSetPropW.Call(uintptr(top), uintptr(unsafe.Pointer(loopTagCanvas)), uintptr(canvas))
	if old != 0 {
		// One reference per tagged window: drop the one the old tag held.
		procGlobalDeleteAtom.Call(old)
	}
}

// tagViewerWindows tags the viewer's windows as showing host, or removes
// the tags for "". It runs on the UI thread.
func (v *screenViewer) tagViewerWindows(host string) {
	v.loopHost = host
	if v.mw != nil && v.canvas != nil {
		tagViewerWindow(v.mw.Handle(), v.canvas.Handle(), host)
	}
	for _, view := range v.views {
		view.tagLoop(host)
	}
}

// tagLoop tags a monitor window as showing host.
func (view *monitorView) tagLoop(host string) {
	if view.mw != nil && view.canvas != nil {
		tagViewerWindow(view.mw.Handle(), view.canvas.Handle(), host)
	}
}
