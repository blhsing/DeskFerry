//go:build windows

package uikit

import (
	"sync"
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// A title bar made of the window's own controls, as browsers put their tabs
// there: the window has no caption, its top strip of controls is where it is
// dragged, double-clicked and right-clicked like a title bar, and the strip
// ends with minimize, maximize and close buttons. Windows keeps the resize
// borders, shadow, snapping and (Windows 11) the snap layouts of the
// maximize button.

const (
	wmNCCalcSize      = 0x0083
	wmNCHitTest       = 0x0084
	wmNCMouseMove     = 0x00A0
	wmNCLButtonDown   = 0x00A1
	wmNCLButtonUp     = 0x00A2
	wmNCLButtonDblClk = 0x00A3
	wmNCMouseLeave    = 0x02A2
	htTransparent     = ^uintptr(0) // -1
	htClient          = 1
	htCaption         = 2
	htMaxButton       = 9
	htTop             = 12
	htTopLeft         = 13
	htTopRight        = 14
	tmeNonClient      = 0x00000010
	smCYSizeFrame     = 33
	smCXPaddedBorder  = 92
)

var (
	user32Titlebar             = windows.NewLazySystemDLL("user32.dll")
	procGetSystemMetricsForDpi = user32Titlebar.NewProc("GetSystemMetricsForDpi")
	procIsZoomed               = user32Titlebar.NewProc("IsZoomed")
	titleBarCallback           = syscall.NewCallback(titleBarProc)
	passiveCallback            = syscall.NewCallback(passiveProc)
	titleBarSubclassID         = uintptr(0x44465442) // "DFTB"
	passiveSubclassID          = uintptr(0x44465450) // "DFTP"
	titleBarsMu                sync.Mutex
	titleBars                  = map[win.HWND]*TitleBar{}
)

// TitleBar is a window's own title bar.
type TitleBar struct {
	mw                      *walk.MainWindow
	strip                   walk.Widget
	minimize, maximize, end *CaptionButton
	tracking                bool
}

// CaptionButtonsWidth is how wide the three window buttons are together,
// in 1/96 inch.
const CaptionButtonsWidth = 3 * captionButtonWidth

// InstallTitleBar turns strip, the window's top row of controls, into its
// title bar. Empty parts of the strip and the controls that only show
// something (labels, marks, dividers) drag the window; buttons and lists
// work as before. minimize, maximize and close are the strip's window
// buttons (see CaptionButtons).
func InstallTitleBar(mw *walk.MainWindow, strip walk.Widget, minimize, maximize, close *CaptionButton) *TitleBar {
	bar := &TitleBar{mw: mw, strip: strip, minimize: minimize, maximize: maximize, end: close}
	hwnd := mw.Handle()
	titleBarsMu.Lock()
	titleBars[hwnd] = bar
	titleBarsMu.Unlock()
	minimize.Clicked().Attach(func() { win.ShowWindow(hwnd, win.SW_MINIMIZE) })
	close.Clicked().Attach(func() { mw.Close() })
	// The maximize button is reached through the window's own hit test, so
	// that Windows 11 shows its snap layouts over it.
	makePassive(maximize.Handle())
	markPassive(strip)
	// walk puts a container of its own between the window and its widgets;
	// the pointer falls through it too, where no widget is.
	for parent := win.GetParent(strip.Handle()); parent != 0 && parent != hwnd; parent = win.GetParent(parent) {
		makePassive(parent)
	}
	procSetWindowSubclass.Call(uintptr(hwnd), titleBarCallback, titleBarSubclassID, 0)
	mw.Disposing().Attach(func() {
		titleBarsMu.Lock()
		delete(titleBars, hwnd)
		titleBarsMu.Unlock()
	})
	// Lay the window out again without its caption.
	win.SetWindowPos(hwnd, 0, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOACTIVATE|win.SWP_FRAMECHANGED)
	bar.followMaximized()
	return bar
}

// markPassive lets the mouse fall through widget and the parts of it that
// take no input to the window, which treats them as its caption.
func markPassive(widget walk.Widget) {
	switch widget.(type) {
	case *IconButton, *CaptionButton, *walk.ComboBox, *walk.LineEdit, *walk.PushButton, *walk.CheckBox:
		return
	}
	makePassive(widget.Handle())
	if container, ok := widget.(walk.Container); ok && container.Children() != nil {
		for i := 0; i < container.Children().Len(); i++ {
			markPassive(container.Children().At(i))
		}
	}
}

func makePassive(hwnd win.HWND) {
	procSetWindowSubclass.Call(uintptr(hwnd), passiveCallback, passiveSubclassID, 0)
}

func passiveProc(hwnd win.HWND, msg uint32, wParam, lParam, _, _ uintptr) uintptr {
	if msg == wmNCHitTest {
		return htTransparent
	}
	result, _, _ := procDefSubclassProc.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return result
}

func titleBarFor(hwnd win.HWND) *TitleBar {
	titleBarsMu.Lock()
	defer titleBarsMu.Unlock()
	return titleBars[hwnd]
}

// nccalcsizeParams is the Win32 NCCALCSIZE_PARAMS structure.
type nccalcsizeParams struct {
	rgrc [3]win.RECT
	pos  uintptr
}

func titleBarProc(hwnd win.HWND, msg uint32, wParam, lParam, _, _ uintptr) uintptr {
	bar := titleBarFor(hwnd)
	if bar == nil {
		result, _, _ := procDefSubclassProc.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
		return result
	}
	switch msg {
	case wmNCCalcSize:
		if wParam == 0 {
			break
		}
		params := (*nccalcsizeParams)(pointerFromHandle(lParam))
		top := params.rgrc[0].Top
		result, _, _ := procDefSubclassProc.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
		// Keep the side and bottom borders Windows computed and give the
		// caption to the client. A maximized window reaches past the
		// screen by its border, which must stay off screen.
		params.rgrc[0].Top = top
		if zoomed(hwnd) {
			params.rgrc[0].Top += int32(frameThickness(hwnd))
		}
		return result
	case wmNCHitTest:
		result, _, _ := procDefSubclassProc.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
		if result != htClient {
			return result
		}
		return bar.hitTest(int32(int16(win.LOWORD(uint32(lParam)))), int32(int16(win.HIWORD(uint32(lParam)))))
	case wmNCMouseMove:
		bar.maximize.setHot(wParam == htMaxButton, bar.maximize.pressed && wParam == htMaxButton)
		if !bar.tracking {
			track := win.TRACKMOUSEEVENT{CbSize: uint32(unsafe.Sizeof(win.TRACKMOUSEEVENT{})), DwFlags: win.TME_LEAVE | tmeNonClient, HwndTrack: hwnd}
			bar.tracking = win.TrackMouseEvent(&track)
		}
	case wmNCMouseLeave:
		bar.tracking = false
		bar.maximize.pressed = false
		bar.maximize.setHot(false, false)
	case wmNCLButtonDown, wmNCLButtonDblClk:
		if wParam == htMaxButton {
			bar.maximize.pressed = true
			bar.maximize.setHot(true, true)
			return 0
		}
	case wmNCLButtonUp:
		if wParam == htMaxButton {
			if bar.maximize.pressed {
				bar.maximize.pressed = false
				bar.maximize.setHot(true, false)
				if zoomed(hwnd) {
					win.ShowWindow(hwnd, win.SW_RESTORE)
				} else {
					win.ShowWindow(hwnd, win.SW_MAXIMIZE)
				}
			}
			return 0
		}
		bar.maximize.pressed = false
	case win.WM_SIZE, win.WM_WINDOWPOSCHANGED:
		bar.followMaximized()
	}
	result, _, _ := procDefSubclassProc.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return result
}

// hitTest says what a point of the client area (in screen pixels) is: the
// top resize edge, the maximize button, the caption, or the client.
func (b *TitleBar) hitTest(x, y int32) uintptr {
	var window win.RECT
	win.GetWindowRect(b.mw.Handle(), &window)
	if !zoomed(b.mw.Handle()) {
		if frame := int32(frameThickness(b.mw.Handle())); y < window.Top+frame {
			switch {
			case x < window.Left+2*frame:
				return htTopLeft
			case x >= window.Right-2*frame:
				return htTopRight
			}
			return htTop
		}
	}
	if inside(b.maximize.Handle(), x, y) {
		return htMaxButton
	}
	if inside(b.strip.Handle(), x, y) {
		return htCaption
	}
	return htClient
}

func inside(hwnd win.HWND, x, y int32) bool {
	var rect win.RECT
	win.GetWindowRect(hwnd, &rect)
	return x >= rect.Left && x < rect.Right && y >= rect.Top && y < rect.Bottom
}

// ShowsRestore reports whether the maximize button shows restore.
func (b *CaptionButton) ShowsRestore() bool { return b.maximized }

// followMaximized shows maximize or restore on the button.
func (b *TitleBar) followMaximized() {
	maximized := zoomed(b.mw.Handle())
	if b.maximize.maximized != maximized {
		b.maximize.maximized = maximized
		b.maximize.announce()
		_ = b.maximize.Invalidate()
	}
}

func zoomed(hwnd win.HWND) bool {
	result, _, _ := procIsZoomed.Call(uintptr(hwnd))
	return result != 0
}

// frameThickness is the height of the resize border a captioned window
// would have at its DPI, in pixels.
func frameThickness(hwnd win.HWND) int {
	dpi := uintptr(win.GetDpiForWindow(hwnd))
	if dpi == 0 {
		dpi = 96
	}
	frame, _, _ := procGetSystemMetricsForDpi.Call(smCYSizeFrame, dpi)
	padding, _, _ := procGetSystemMetricsForDpi.Call(smCXPaddedBorder, dpi)
	return int(frame + padding)
}

// captionButtonWidth is a window button's width, as Windows draws them.
const captionButtonWidth = 46

// Caption button kinds.
const (
	CaptionMinimize = iota
	CaptionMaximize
	CaptionClose
)

// CaptionButton is a minimize, maximize/restore or close button drawn like
// Windows' own: flat, full height, the close button red under the pointer.
type CaptionButton struct {
	*walk.CustomWidget
	kind      int
	hover     bool
	pressed   bool
	tracking  bool
	maximized bool
	clicked   walk.EventPublisher
}

// CreateLayoutItem keeps the button at its fixed size.
func (b *CaptionButton) CreateLayoutItem(*walk.LayoutContext) walk.LayoutItem {
	return &fixedLayoutItem{}
}

// Clicked is published when the button is pressed and released over it.
func (b *CaptionButton) Clicked() *walk.Event { return b.clicked.Event() }

func (b *CaptionButton) name() string {
	switch b.kind {
	case CaptionMinimize:
		return "Minimize"
	case CaptionClose:
		return "Close"
	}
	if b.maximized {
		return "Restore"
	}
	return "Maximize"
}

func (b *CaptionButton) announce() {
	_ = b.Accessibility().SetName(b.name())
	_ = b.SetToolTipText(b.name())
}

func (b *CaptionButton) setHot(hover, pressed bool) {
	if b.hover != hover || b.pressed != pressed {
		b.hover = hover
		b.pressed = pressed
		_ = b.Invalidate()
	}
}

// WndProc tracks the pointer for the minimize and close buttons; the
// maximize button gets its pointer state from the window (InstallTitleBar).
func (b *CaptionButton) WndProc(hwnd win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case win.WM_MOUSEMOVE:
		if !b.tracking {
			track := win.TRACKMOUSEEVENT{CbSize: uint32(unsafe.Sizeof(win.TRACKMOUSEEVENT{})), DwFlags: win.TME_LEAVE, HwndTrack: hwnd}
			b.tracking = win.TrackMouseEvent(&track)
		}
		b.setHot(true, b.pressed)
	case win.WM_MOUSELEAVE:
		b.tracking = false
		b.setHot(false, b.pressed)
	case win.WM_LBUTTONDOWN, win.WM_LBUTTONDBLCLK:
		win.SetCapture(hwnd)
		b.setHot(true, true)
		return 0
	case win.WM_LBUTTONUP:
		if b.pressed {
			win.ReleaseCapture()
			x := int(int16(win.LOWORD(uint32(lParam))))
			y := int(int16(win.HIWORD(uint32(lParam))))
			bounds := clientBounds(hwnd)
			over := x >= 0 && y >= 0 && x < bounds.Width && y < bounds.Height
			b.setHot(over, false)
			if over {
				b.clicked.Publish()
			}
		}
		return 0
	case win.WM_CAPTURECHANGED:
		if b.pressed && win.HWND(lParam) != hwnd {
			b.setHot(false, false)
		}
	}
	return b.CustomWidget.WndProc(hwnd, msg, wParam, lParam)
}

func (b *CaptionButton) paint(canvas *walk.Canvas, _ walk.Rectangle) error {
	bounds := b.ClientBoundsPixels()
	background := BackgroundColor(b)
	glyph := ColorDarkText
	if !isDark(background) {
		glyph = ColorText
	}
	switch {
	case b.kind == CaptionClose && b.pressed:
		background, glyph = walk.RGB(0x94, 0x14, 0x12), walk.RGB(0xFF, 0xFF, 0xFF)
	case b.kind == CaptionClose && b.hover:
		background, glyph = walk.RGB(0xC4, 0x2B, 0x1C), walk.RGB(0xFF, 0xFF, 0xFF)
	case b.pressed:
		background = mix(background, glyph, 0.18)
	case b.hover:
		background = mix(background, glyph, 0.1)
	}
	hdc := canvas.HDC()
	fillRect(hdc, bounds, background)
	scale := float64(b.DPI()) / 96
	unit := func(v float64) int { return int(v*scale + 0.5) }
	line := max(1, unit(1))
	size := unit(10)
	left := (bounds.Width - size) / 2
	top := (bounds.Height - size) / 2
	switch b.kind {
	case CaptionMinimize:
		fillRect(hdc, walk.Rectangle{X: left, Y: top + size/2, Width: size, Height: line}, glyph)
	case CaptionMaximize:
		if b.maximized {
			offset := unit(2)
			outlineRect(hdc, walk.Rectangle{X: left + offset, Y: top, Width: size - offset, Height: size - offset}, line, glyph)
			box := walk.Rectangle{X: left, Y: top + offset, Width: size - offset, Height: size - offset}
			fillRect(hdc, box, background)
			outlineRect(hdc, box, line, glyph)
		} else {
			outlineRect(hdc, walk.Rectangle{X: left, Y: top, Width: size, Height: size}, line, glyph)
		}
	case CaptionClose:
		pen, _, _ := procCreatePen.Call(win.PS_SOLID, uintptr(line), uintptr(glyph))
		previous := win.SelectObject(hdc, win.HGDIOBJ(pen))
		win.MoveToEx(hdc, left, top, nil)
		win.LineTo(hdc, int32(left+size+1), int32(top+size+1))
		win.MoveToEx(hdc, left+size, top, nil)
		win.LineTo(hdc, int32(left-1), int32(top+size+1))
		win.SelectObject(hdc, previous)
		win.DeleteObject(win.HGDIOBJ(pen))
	}
	return nil
}

// outlineRect draws a rectangle's outline width pixels thick.
func outlineRect(hdc win.HDC, r walk.Rectangle, width int, color walk.Color) {
	fillRect(hdc, walk.Rectangle{X: r.X, Y: r.Y, Width: r.Width, Height: width}, color)
	fillRect(hdc, walk.Rectangle{X: r.X, Y: r.Y + r.Height - width, Width: r.Width, Height: width}, color)
	fillRect(hdc, walk.Rectangle{X: r.X, Y: r.Y, Width: width, Height: r.Height}, color)
	fillRect(hdc, walk.Rectangle{X: r.X + r.Width - width, Y: r.Y, Width: width, Height: r.Height}, color)
}

// CaptionButtons is the declarative form of the three window buttons, for
// the end of a title strip.
type CaptionButtons struct {
	Minimize, Maximize, Close **CaptionButton
}

// Create implements declarative.Widget.
func (d CaptionButtons) Create(builder *Builder) error {
	for _, item := range []struct {
		kind   int
		assign **CaptionButton
	}{{CaptionMinimize, d.Minimize}, {CaptionMaximize, d.Maximize}, {CaptionClose, d.Close}} {
		button := &CaptionButton{kind: item.kind}
		widget, err := walk.NewCustomWidgetPixels(builder.Parent(), 0, button.paint)
		if err != nil {
			return err
		}
		button.CustomWidget = widget
		if err := walk.InitWrapperWindow(button); err != nil {
			widget.Dispose()
			return err
		}
		widget.SetPaintMode(walk.PaintNoErase)
		widget.SetInvalidatesOnResize(true)
		if item.assign != nil {
			*item.assign = button
		}
		if err := builder.InitWidget(buttonDecl{Alignment: AlignHCenterVCenter}, button, func() error {
			// As tall as a toolbar row: an icon button and its margins.
			size := walk.Size{Width: captionButtonWidth, Height: IconButtonSize + 2*Space4}
			_ = button.SetMinMaxSize(size, size)
			_ = button.Accessibility().SetRole(walk.AccRolePushbutton)
			button.announce()
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}
