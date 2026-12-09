//go:build windows

package homewindows

import (
	"time"

	"deskferry/windows/uikit"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

// barNotice is a one-line note just below the full-screen bar, where the
// status line is out of sight: a clipboard copy's progress and when it has
// reached the other PC.
type barNotice struct {
	mw    *walk.MainWindow
	label *walk.Label
	hide  *time.Timer
}

// barNoticeLinger is how long a finished copy's note stays up.
const barNoticeLinger = 4 * time.Second

// showBarNotice shows text below the full-screen bar, for linger when it is
// more than zero, else until replaced. It does nothing outside full screen.
func (v *screenViewer) showBarNotice(text string, linger time.Duration) {
	v.onUI(func() {
		bar := v.bar
		if bar == nil || bar.mw == nil {
			return
		}
		notice := bar.notice
		if notice == nil {
			notice = &barNotice{}
			window := MainWindow{
				AssignTo:   &notice.mw,
				Title:      "DeskFerry notice",
				Font:       uikit.BodyFont(),
				Background: SolidColorBrush{Color: uikit.ColorDarkSurface},
				Layout:     HBox{Margins: Margins{Left: uikit.Space8, Top: uikit.Space4, Right: uikit.Space8, Bottom: uikit.Space4}},
				Children: []Widget{
					Label{AssignTo: &notice.label, TextColor: uikit.ColorDarkText},
				},
			}
			if err := window.Create(); err != nil {
				return
			}
			hwnd := notice.mw.Handle()
			setWindowLongPtrSVW.Call(uintptr(hwnd), int32ToUintptr(gwlStyle), wsPopup|wsBorder)
			exStyle, _, _ := getWindowLongPtrSVW.Call(uintptr(hwnd), int32ToUintptr(gwlExStyle))
			setWindowLongPtrSVW.Call(uintptr(hwnd), int32ToUintptr(gwlExStyle), exStyle|wsExToolWindow|wsExNoActivate)
			// Owned by the bar, so it stays above the full-screen picture
			// and closes with the bar.
			setWindowLongPtrSVW.Call(uintptr(hwnd), int32ToUintptr(gwlpHwndParent), uintptr(bar.mw.Handle()))
			bar.notice = notice
		}
		if notice.hide != nil {
			notice.hide.Stop()
			notice.hide = nil
		}
		_ = notice.label.SetText(text)
		v.placeBarNotice(bar)
		win.ShowWindow(notice.mw.Handle(), win.SW_SHOWNOACTIVATE)
		if linger > 0 {
			notice.hide = time.AfterFunc(linger, func() {
				v.onUI(func() {
					if v.bar == bar && bar.notice == notice && notice.hide != nil {
						notice.hide = nil
						win.ShowWindow(notice.mw.Handle(), win.SW_HIDE)
					}
				})
			})
		}
	})
}

// placeBarNotice sizes the note to its text and centres it just below the
// bar.
func (v *screenViewer) placeBarNotice(bar *floatingBar) {
	notice := bar.notice
	if notice == nil {
		return
	}
	hwnd := notice.mw.Handle()
	dpi := int(win.GetDpiForWindow(hwnd))
	if dpi <= 0 {
		dpi = 96
	}
	scale := func(value int) int { return value * dpi / 96 }
	text := notice.label.SizeHint()
	width := text.Width + scale(2*uikit.Space8+2)
	height := max(text.Height, scale(16)) + scale(2*uikit.Space4+2)
	bounds := bar.mw.BoundsPixels()
	x := bounds.X + (bounds.Width-width)/2
	y := bounds.Y + bounds.Height + scale(uikit.Space4)
	win.SetWindowPos(hwnd, win.HWND_TOP, int32(x), int32(y), int32(width), int32(height), win.SWP_NOACTIVATE|swpFrameChanged)
}
