//go:build windows

package uikit

import (
	"unsafe"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
	"github.com/lxn/win"
)

const (
	// IconButtonSize is the side of an icon button.
	IconButtonSize = 32
	// iconButtonIcon is the side of the icon inside it.
	iconButtonIcon = 20
	// NarrowButtonWidth is the width of a narrow icon button: the arrow
	// beside a button that opens its menu.
	NarrowButtonWidth = 16
	// ToolbarDividerHeight is the height of the line between toolbar groups.
	ToolbarDividerHeight = 20
	// toolbarDividerWidth is the divider's width: a one-unit line with Space4
	// either side.
	toolbarDividerWidth = 2*Space4 + 1
)

// IconButton is a square toolbar button that shows a vector icon instead of
// a caption. Its tooltip says what it does, and its name is what assistive
// technology announces. A checked button is a toggle that is on.
//
// A disabled IconButton stays an enabled window that ignores clicks and
// leaves the tab order, because Windows shows no tooltip over a disabled
// window and the tooltip is where a disabled button says why.
type IconButton struct {
	*walk.CustomWidget
	icon     Icon
	name     string
	disabled bool
	checked  bool
	hover    bool
	pressed  bool
	tracking bool
	// keyboard is set while the focus came from, or was used with, the
	// keyboard; only then is the focus ring drawn.
	keyboard bool
	// narrow buttons are NarrowButtonWidth wide.
	narrow  bool
	clicked walk.EventPublisher
}

// NewIconButton creates an icon button. name is its accessible name.
func NewIconButton(parent walk.Container, icon Icon, name string) (*IconButton, error) {
	button := &IconButton{icon: icon, name: name}
	widget, err := walk.NewCustomWidgetPixels(parent, win.WS_TABSTOP, button.paint)
	if err != nil {
		return nil, err
	}
	button.CustomWidget = widget
	if err := walk.InitWrapperWindow(button); err != nil {
		widget.Dispose()
		return nil, err
	}
	widget.SetPaintMode(walk.PaintNoErase)
	widget.SetInvalidatesOnResize(true)
	button.applySize()
	_ = button.Accessibility().SetRole(walk.AccRolePushbutton)
	button.announce()
	return button, nil
}

func (b *IconButton) applySize() {
	size := walk.Size{Width: IconButtonSize, Height: IconButtonSize}
	if b.narrow {
		size.Width = NarrowButtonWidth
	}
	_ = b.SetMinMaxSize(size, size)
}

// CreateLayoutItem keeps the button at its fixed size.
func (b *IconButton) CreateLayoutItem(*walk.LayoutContext) walk.LayoutItem {
	return &fixedLayoutItem{}
}

// Icon returns the icon shown.
func (b *IconButton) Icon() Icon { return b.icon }

// SetIcon changes the icon.
func (b *IconButton) SetIcon(icon Icon) {
	if icon.name == b.icon.name {
		return
	}
	b.icon = icon
	_ = b.Invalidate()
}

// Name returns the accessible name.
func (b *IconButton) Name() string { return b.name }

// SetName changes the accessible name.
func (b *IconButton) SetName(name string) {
	if name == b.name {
		return
	}
	b.name = name
	b.announce()
}

// SetToolTipText sets the tooltip, which is also the accessible description.
func (b *IconButton) SetToolTipText(text string) error {
	if text == b.ToolTipText() {
		return nil
	}
	_ = b.Accessibility().SetDescription(text)
	return b.CustomWidget.SetToolTipText(text)
}

// Checked reports whether the toggle is on.
func (b *IconButton) Checked() bool { return b.checked }

// SetChecked turns the toggle's on look on or off.
func (b *IconButton) SetChecked(checked bool) {
	if checked == b.checked {
		return
	}
	b.checked = checked
	b.announce()
	_ = b.Invalidate()
}

// Enabled reports whether the button reacts to clicks.
func (b *IconButton) Enabled() bool { return !b.disabled }

// SetEnabled enables or disables the button. A disabled button is dimmed,
// ignores clicks and the keyboard, and still shows its tooltip.
func (b *IconButton) SetEnabled(enabled bool) {
	if enabled == !b.disabled {
		return
	}
	b.disabled = !enabled
	b.pressed = false
	style := uint32(win.GetWindowLong(b.Handle(), win.GWL_STYLE))
	if enabled {
		style |= win.WS_TABSTOP
	} else {
		style &^= win.WS_TABSTOP
	}
	win.SetWindowLong(b.Handle(), win.GWL_STYLE, int32(style))
	b.announce()
	_ = b.Invalidate()
}

// Clicked is published when the button is activated.
func (b *IconButton) Clicked() *walk.Event { return b.clicked.Event() }

// announce keeps the window text and the accessibility state current.
func (b *IconButton) announce() {
	setWindowText(b.Handle(), b.name)
	_ = b.Accessibility().SetName(b.name)
	state := walk.AccStateNormal
	if b.disabled {
		state |= walk.AccStateUnavailable
	} else {
		state |= walk.AccStateFocusable
		if b.Focused() {
			state |= walk.AccStateFocused
		}
	}
	if b.checked {
		// A toggle button that is on reports itself as pressed.
		state |= walk.AccStatePressed
	}
	_ = b.Accessibility().SetState(state)
}

func (b *IconButton) click() {
	if b.disabled || !b.Visible() {
		return
	}
	b.clicked.Publish()
}

// showsFocus reports whether to draw the focus ring: the button has the
// focus and got it from the keyboard. A click moves the focus too, but a
// ring around the button just clicked would read as another state.
func (b *IconButton) showsFocus() bool {
	return !b.disabled && b.keyboard && b.Focused()
}

// WndProc handles hover, press, focus and keyboard activation.
func (b *IconButton) WndProc(hwnd win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case win.WM_MOUSEMOVE:
		if !b.tracking {
			track := win.TRACKMOUSEEVENT{CbSize: uint32(unsafe.Sizeof(win.TRACKMOUSEEVENT{})), DwFlags: win.TME_LEAVE, HwndTrack: hwnd}
			b.tracking = win.TrackMouseEvent(&track)
		}
		if !b.hover {
			b.hover = true
			_ = b.Invalidate()
		}
	case win.WM_MOUSELEAVE:
		b.tracking = false
		b.hover = false
		_ = b.Invalidate()
	case win.WM_LBUTTONDOWN, win.WM_LBUTTONDBLCLK:
		if b.disabled {
			// Not a click target: keep the focus where it is.
			return 0
		}
		win.SetFocus(hwnd)
		win.SetCapture(hwnd)
		b.pressed = true
		_ = b.Invalidate()
	case win.WM_LBUTTONUP:
		if b.pressed {
			b.pressed = false
			win.ReleaseCapture()
			_ = b.Invalidate()
			x := int(int16(win.LOWORD(uint32(lParam))))
			y := int(int16(win.HIWORD(uint32(lParam))))
			bounds := clientBounds(hwnd)
			if x >= 0 && y >= 0 && x < bounds.Width && y < bounds.Height {
				b.click()
			}
			return 0
		}
		if b.disabled {
			return 0
		}
	case win.WM_CAPTURECHANGED:
		// walk's base WndProc calls SetCapture again on mouse-down, which
		// notifies this same window; only a capture lost to another window
		// cancels the press.
		if b.pressed && win.HWND(lParam) != hwnd {
			b.pressed = false
			_ = b.Invalidate()
		}
	case win.WM_SETFOCUS:
		b.keyboard = win.GetKeyState(win.VK_TAB) < 0
		b.announce()
		_ = b.Invalidate()
	case win.WM_KILLFOCUS:
		b.keyboard = false
		b.announce()
		_ = b.Invalidate()
	case win.WM_GETDLGCODE:
		code := uintptr(win.DLGC_BUTTON)
		if lParam != 0 && !b.disabled {
			message := (*win.MSG)(pointerFromHandle(lParam))
			if message.Message == win.WM_KEYDOWN && message.WParam == win.VK_RETURN {
				code |= win.DLGC_WANTMESSAGE
			}
		}
		return code
	case win.WM_KEYDOWN:
		if !b.keyboard {
			b.keyboard = true
			_ = b.Invalidate()
		}
		if wParam == win.VK_SPACE || wParam == win.VK_RETURN {
			b.click()
			return 0
		}
	}
	return b.CustomWidget.WndProc(hwnd, msg, wParam, lParam)
}

// iconButtonLook is how an icon button is painted in one state.
type iconButtonLook struct {
	plate     walk.Color // the rounded background
	hasPlate  bool
	border    walk.Color // the plate's outline
	hasBorder bool
	icon      walk.Color
}

// mix blends amount (0..1) of b into a.
func mix(a, b walk.Color, amount float64) walk.Color {
	channel := func(x, y byte) byte {
		return byte(float64(x)*(1-amount) + float64(y)*amount + 0.5)
	}
	return walk.RGB(channel(a.R(), b.R()), channel(a.G(), b.G()), channel(a.B(), b.B()))
}

// isDark reports whether a background takes the dark theme's colours.
func isDark(color walk.Color) bool {
	return 299*int(color.R())+587*int(color.G())+114*int(color.B()) < 128*1000
}

// iconButtonLookFor picks the colours of an icon button on a background.
// Resting, the icon sits directly on the bar. Hover and press put a plate
// under it. On (checked) fills the plate with the primary tint, outlines it
// and colours the icon primary. Disabled dims the icon and, when it is on,
// keeps a faint outline so the remembered choice stays visible.
func iconButtonLookFor(background walk.Color, enabled, checked, hover, pressed bool) iconButtonLook {
	icon, strong, muted, accent, lift, accentIcon := ColorTextSecondary, ColorText, ColorTextMuted, ColorPrimary, ColorText, ColorPrimaryHover
	hoverLift, pressLift, onTint, onHover, onPress, onBorder := 0.07, 0.13, 0.12, 0.18, 0.24, 0.55
	if isDark(background) {
		icon, strong, muted, accent, lift = ColorDarkTextSecondary, ColorDarkText, ColorDarkTextMuted, ColorDarkPrimary, ColorDarkText
		accentIcon = mix(ColorDarkPrimary, ColorDarkText, 0.45)
		hoverLift, pressLift, onTint, onHover, onPress, onBorder = 0.10, 0.18, 0.26, 0.34, 0.42, 0.70
	}
	switch {
	case !enabled && checked:
		return iconButtonLook{
			plate: mix(background, accent, onTint*0.4), hasPlate: true,
			border: mix(background, accent, onBorder*0.4), hasBorder: true,
			icon: mix(background, muted, 0.55),
		}
	case !enabled:
		return iconButtonLook{icon: mix(background, muted, 0.55)}
	case checked:
		tint := onTint
		switch {
		case pressed:
			tint = onPress
		case hover:
			tint = onHover
		}
		return iconButtonLook{
			plate: mix(background, accent, tint), hasPlate: true,
			border: mix(background, accent, onBorder), hasBorder: true,
			icon: accentIcon,
		}
	case pressed:
		return iconButtonLook{plate: mix(background, lift, pressLift), hasPlate: true, icon: strong}
	case hover:
		return iconButtonLook{plate: mix(background, lift, hoverLift), hasPlate: true, icon: strong}
	}
	return iconButtonLook{icon: icon}
}

// renderIconButton draws an icon button of width x height pixels at scale
// pixels per 1/96 inch.
func renderIconButton(width, height int, scale float64, background walk.Color, icon Icon, look iconButtonLook, focus bool) *pixmap {
	canvas := newPixmap(width, height, background)
	radius := ControlRadius * scale
	line := max(1, float64(int(scale+0.5)))
	if look.hasPlate {
		canvas.fillRoundRect(0, 0, float64(width), float64(height), radius, look.plate)
	}
	if look.hasBorder {
		canvas.strokeRoundRect(0, 0, float64(width), float64(height), radius, line, look.border)
	}
	if focus {
		ring := ColorPrimary
		if isDark(background) {
			ring = ColorDarkPrimary
		}
		canvas.strokeRoundRect(0, 0, float64(width), float64(height), radius, 2*line, ring)
	}
	size := int(iconButtonIcon*scale + 0.5)
	canvas.drawIcon(icon, (width-size)/2, (height-size)/2, size, look.icon)
	return canvas
}

func (b *IconButton) paint(canvas *walk.Canvas, _ walk.Rectangle) error {
	bounds := b.ClientBoundsPixels()
	background := BackgroundColor(b)
	look := iconButtonLookFor(background, !b.disabled, b.checked, b.hover, b.hover && b.pressed)
	image := renderIconButton(bounds.Width, bounds.Height, float64(b.DPI())/96, background, b.icon, look, b.showsFocus())
	blitPixmap(canvas.HDC(), 0, 0, image)
	return nil
}

// blitPixmap copies a pixmap to hdc through a DIB section.
func blitPixmap(hdc win.HDC, x, y int, image *pixmap) {
	if image == nil || image.width <= 0 || image.height <= 0 {
		return
	}
	header := win.BITMAPINFOHEADER{
		BiSize:        uint32(unsafe.Sizeof(win.BITMAPINFOHEADER{})),
		BiWidth:       int32(image.width),
		BiHeight:      -int32(image.height),
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: win.BI_RGB,
	}
	var pixels unsafe.Pointer
	bitmap := win.CreateDIBSection(0, &header, win.DIB_RGB_COLORS, &pixels, 0, 0)
	if bitmap == 0 || pixels == nil {
		return
	}
	defer win.DeleteObject(win.HGDIOBJ(bitmap))
	copy(unsafe.Slice((*byte)(pixels), len(image.pix)), image.pix)
	mem := win.CreateCompatibleDC(hdc)
	if mem == 0 {
		return
	}
	defer win.DeleteDC(mem)
	previous := win.SelectObject(mem, win.HGDIOBJ(bitmap))
	win.BitBlt(hdc, int32(x), int32(y), int32(image.width), int32(image.height), mem, 0, 0, win.SRCCOPY)
	win.SelectObject(mem, previous)
}

// ToolbarButton is the declarative form of IconButton.
type ToolbarButton struct {
	AssignTo    **IconButton
	Icon        Icon
	Name        string
	ToolTipText string
	Checked     bool
	// Narrow makes a NarrowButtonWidth wide button, for a menu arrow.
	Narrow    bool
	OnClicked walk.EventHandler
}

// Create implements declarative.Widget.
func (d ToolbarButton) Create(builder *Builder) error {
	button, err := NewIconButton(builder.Parent(), d.Icon, d.Name)
	if err != nil {
		return err
	}
	if d.AssignTo != nil {
		*d.AssignTo = button
	}
	return builder.InitWidget(buttonDecl{Alignment: AlignHCenterVCenter}, button, func() error {
		if d.OnClicked != nil {
			button.Clicked().Attach(d.OnClicked)
		}
		// InitWidget cleared the size limits the declaration does not carry.
		button.narrow = d.Narrow
		button.applySize()
		button.SetChecked(d.Checked)
		if d.ToolTipText != "" {
			return button.SetToolTipText(d.ToolTipText)
		}
		return nil
	})
}

// ToolbarDivider is a short vertical line between groups of toolbar
// controls, with Space4 of room either side.
type ToolbarDivider struct{}

// Create implements declarative.Widget.
func (ToolbarDivider) Create(builder *Builder) error {
	var widget *walk.CustomWidget
	paint := func(canvas *walk.Canvas, _ walk.Rectangle) error {
		bounds := widget.ClientBoundsPixels()
		background := BackgroundColor(widget)
		fillRect(canvas.HDC(), bounds, background)
		color := ColorBorder
		if isDark(background) {
			color = mix(ColorDarkBorder, ColorDarkTextMuted, 0.25)
		}
		line := max(1, walk.IntFrom96DPI(1, widget.DPI()))
		fillRect(canvas.HDC(), walk.Rectangle{X: (bounds.Width - line) / 2, Width: line, Height: bounds.Height}, color)
		return nil
	}
	created, err := walk.NewCustomWidgetPixels(builder.Parent(), 0, paint)
	if err != nil {
		return err
	}
	widget = created
	if err := walk.InitWrapperWindow(&fixedCustomWidget{CustomWidget: created}); err != nil {
		created.Dispose()
		return err
	}
	widget.SetPaintMode(walk.PaintNoErase)
	widget.SetInvalidatesOnResize(true)
	_ = widget.Accessibility().SetRole(walk.AccRoleSeparator)
	fixed := Size{Width: toolbarDividerWidth, Height: ToolbarDividerHeight}
	return builder.InitWidget(appMarkDecl{MinSize: fixed, MaxSize: fixed, Alignment: AlignHCenterVCenter}, widget, nil)
}
