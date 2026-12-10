//go:build windows

package homewindows

import (
	"bytes"
	"image/png"
	"syscall"
	"unsafe"

	"deskferry/internal/clipdata"
	"deskferry/internal/winclip"
	"deskferry/windows/uikit"

	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// The camera button takes a screenshot of the Work PC's screen to the
// clipboard or to a PNG file, as chosen with the arrow beside it; the
// choice is remembered per destination.

var (
	user32Screenshot   = windows.NewLazySystemDLL("user32.dll")
	procAppendMenuW    = user32Screenshot.NewProc("AppendMenuW")
	procTrackPopupMenu = user32Screenshot.NewProc("TrackPopupMenu")
	procDestroyMenu    = user32Screenshot.NewProc("DestroyMenu")
)

const (
	mfString        = 0x0000
	mfChecked       = 0x0008
	tpmRightAlign   = 0x0008
	tpmReturnCmd    = 0x0100
	tpmTopAlign     = 0x0000
	screenshotToPNG = 1
	screenshotToCB  = 2
)

// screenshotToClipboard reports whether the camera copies to the clipboard.
func (v *screenViewer) screenshotToClipboard() bool {
	toggles := loadViewerToggles(v.cfg.SelectedDestination)
	return toggles.on(toggles.ScreenshotToClipboard, false)
}

// takeScreenshot is the camera button: a screenshot where it was last sent.
func (v *screenViewer) takeScreenshot() {
	if v.screenshotToClipboard() {
		v.copyScreenshot()
		return
	}
	v.savePNG()
}

// screenshotTip is the camera button's tooltip.
func (v *screenViewer) screenshotTip() string {
	if v.screenshotToClipboard() {
		return toolbarTip("Copy screenshot", "Copy the current screen to the clipboard as an image. The arrow beside it chooses where screenshots go.", "")
	}
	return toolbarTip("Save screenshot as PNG", "Save the current screen as a PNG image. The arrow beside it chooses where screenshots go.", "")
}

// showCameraTips shows on every camera button where a screenshot goes.
func (v *screenViewer) showCameraTips() {
	name, tip := "Save screenshot as PNG", v.screenshotTip()
	if v.screenshotToClipboard() {
		name = "Copy screenshot"
	}
	for _, button := range []*uikit.IconButton{v.cameraButton, v.barCamera()} {
		if button != nil {
			button.SetName(name)
			_ = button.SetToolTipText(tip)
		}
	}
}

func (v *screenViewer) barCamera() *uikit.IconButton {
	if v.bar == nil {
		return nil
	}
	return v.bar.camera
}

// showScreenshotMenu opens the camera's menu below anchor: where screenshots
// go. Choosing remembers it and takes a screenshot there at once.
func (v *screenViewer) showScreenshotMenu(anchor *uikit.IconButton) {
	menu := win.CreatePopupMenu()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(uintptr(menu))
	toClipboard := v.screenshotToClipboard()
	add := func(id uintptr, text string, checked bool) {
		flags := uintptr(mfString)
		if checked {
			flags |= mfChecked
		}
		label, _ := syscall.UTF16PtrFromString(text)
		procAppendMenuW.Call(uintptr(menu), flags, id, uintptr(unsafe.Pointer(label)))
	}
	add(screenshotToCB, "Copy to clipboard", toClipboard)
	add(screenshotToPNG, "Save as PNG...", !toClipboard)
	var rect win.RECT
	win.GetWindowRect(anchor.Handle(), &rect)
	owner := win.GetAncestor(anchor.Handle(), win.GA_ROOT)
	choice, _, _ := procTrackPopupMenu.Call(uintptr(menu), tpmReturnCmd|tpmRightAlign|tpmTopAlign, uintptr(rect.Right), uintptr(rect.Bottom), 0, uintptr(owner), 0)
	if choice != screenshotToCB && choice != screenshotToPNG {
		return
	}
	v.saveToggle(func(t *viewerToggles) { t.ScreenshotToClipboard = boolOf(choice == screenshotToCB) })
	v.showCameraTips()
	v.takeScreenshot()
}

// copyScreenshot puts the Work PC's current screen on this PC's clipboard,
// as PNG and as a bitmap for programs that read only that.
func (v *screenViewer) copyScreenshot() {
	client := v.liveClient()
	if client == nil {
		v.setStatus("Wait for the Work PC's screen before copying a screenshot.")
		return
	}
	frame, _, _ := client.Snapshot()
	if frame == nil {
		v.setStatus("Wait for the Work PC's screen before copying a screenshot.")
		return
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, frame); err != nil {
		v.setStatus("Could not copy the screenshot: " + err.Error())
		return
	}
	data := &clipdata.Data{Items: []clipdata.Item{{Format: clipdata.PNG, Data: encoded.Bytes()}}}
	if err := winclip.Write(data, ""); err != nil {
		v.setStatus("Could not copy the screenshot: " + err.Error())
		return
	}
	// The screenshot is for this PC: clipboard sync must not send it to the
	// Work PC it came from.
	v.clip.mu.Lock()
	v.clip.ownSeq = winclip.Sequence()
	v.clip.lastDigest = data.Digest()
	v.clip.mu.Unlock()
	v.setStatus("Screenshot copied to the clipboard.")
}
