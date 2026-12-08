//go:build windows

package uikit

import (
	"syscall"
	"unsafe"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"golang.org/x/sys/windows"
)

// comboBoxInfo is the Win32 COMBOBOXINFO structure.
type comboBoxInfo struct {
	size        uint32
	item        win.RECT
	button      win.RECT
	buttonState uint32
	combo       win.HWND
	edit        win.HWND
	list        win.HWND
}

// FitComboBox makes a combo box as wide as its widest value needs, plus the
// drop-down button and the control's own padding, instead of stretching with
// the layout. The width is measured with the control's font at its monitor's
// DPI, and measured again when that DPI changes. extra lists texts the
// program itself may put in an editable box that are not in the list.
//
// walk special-cases *walk.ComboBox in its layout and colour handling, so
// the box is sized through its minimum and maximum size, not wrapped.
func FitComboBox(box *walk.ComboBox, extra ...string) {
	// The control reports its button and text rectangles only once it has a
	// real size; it gets its measured size from the first layout pass.
	nominal := walk.SizeFrom96DPI(walk.Size{Width: 160, Height: 24}, box.DPI())
	win.SetWindowPos(box.Handle(), 0, 0, 0, int32(nominal.Width), int32(nominal.Height), win.SWP_NOMOVE|win.SWP_NOZORDER|win.SWP_NOACTIVATE)
	fittedDPI := 0
	fit := func() {
		dpi := box.DPI()
		if dpi == fittedDPI {
			return
		}
		fittedDPI = dpi
		// walk lays out in whole 1/96 inch units: round up, so the box is
		// never narrower than measured.
		width := (comboFittedWidth(box, extra)*96 + dpi - 1) / dpi
		previous := box.MinSize()
		_ = box.SetMinMaxSize(walk.Size{Width: width}, walk.Size{Width: width})
		if previous.Width != width {
			box.RequestLayout()
		}
	}
	fit()
	centreComboBox(box)
	// A DPI change rescales the box, which is the cue to measure again with
	// the font of the new DPI.
	box.SizeChanged().Attach(fit)
}

// comboValues lists every text the box can show.
func comboValues(box *walk.ComboBox, extra []string) []string {
	hwnd := box.Handle()
	count := int(int32(win.SendMessage(hwnd, win.CB_GETCOUNT, 0, 0)))
	values := make([]string, 0, count+len(extra))
	for index := 0; index < count; index++ {
		length := int(int32(win.SendMessage(hwnd, win.CB_GETLBTEXTLEN, uintptr(index), 0)))
		if length <= 0 {
			continue
		}
		buffer := make([]uint16, length+1)
		win.SendMessage(hwnd, win.CB_GETLBTEXT, uintptr(index), uintptr(unsafe.Pointer(&buffer[0])))
		values = append(values, syscall.UTF16ToString(buffer))
	}
	return append(values, extra...)
}

// comboFittedWidth is the outer width, in native pixels, at which the widest
// value is shown in full.
func comboFittedWidth(box *walk.ComboBox, extra []string) int {
	hwnd := box.Handle()
	text := 0
	if hdc := win.GetDC(hwnd); hdc != 0 {
		if font := win.SendMessage(hwnd, win.WM_GETFONT, 0, 0); font != 0 {
			previous := win.SelectObject(hdc, win.HGDIOBJ(font))
			for _, value := range comboValues(box, extra) {
				units := syscall.StringToUTF16(value)
				var size win.SIZE
				if len(units) > 1 && win.GetTextExtentPoint32(hdc, &units[0], int32(len(units)-1), &size) {
					text = max(text, int(size.CX))
				}
			}
			win.SelectObject(hdc, previous)
		}
		win.ReleaseDC(hwnd, hdc)
	}
	return text + comboChromeWidth(hwnd, box.DPI())
}

// comboChromeWidth is everything in the control's width that is not the text
// itself: its borders, the drop-down button and the padding around the text.
func comboChromeWidth(hwnd win.HWND, dpi int) int {
	var window win.RECT
	win.GetWindowRect(hwnd, &window)
	info := comboBoxInfo{size: uint32(unsafe.Sizeof(comboBoxInfo{}))}
	outer := int(window.Right - window.Left)
	textArea := 0
	if win.SendMessage(hwnd, win.CB_GETCOMBOBOXINFO, 0, uintptr(unsafe.Pointer(&info))) != 0 {
		textArea = int(info.item.Right - info.item.Left)
	}
	// One pixel keeps the caret clear of the last character.
	chrome := walk.IntFrom96DPI(1, dpi)
	if textArea <= 0 || outer <= textArea {
		// Not laid out yet: the system's button width and edge sizes.
		chrome += int(win.GetSystemMetricsForDpi(win.SM_CXVSCROLL, uint32(dpi))) + 4*int(win.GetSystemMetricsForDpi(win.SM_CXEDGE, uint32(dpi)))
	} else {
		chrome += outer - textArea
	}
	if info.edit != 0 {
		// An editable box draws its text inside the edit control's margins.
		margins := uint32(win.SendMessage(info.edit, win.EM_GETMARGINS, 0, 0))
		chrome += int(win.LOWORD(margins)) + int(win.HIWORD(margins))
	} else {
		// A drop-down list pads its text by an edge either side.
		chrome += 2 * int(win.GetSystemMetricsForDpi(win.SM_CXEDGE, uint32(dpi)))
	}
	return chrome
}

var (
	comctl32              = windows.NewLazySystemDLL("comctl32.dll")
	procSetWindowSubclass = comctl32.NewProc("SetWindowSubclass")
	procDefSubclassProc   = comctl32.NewProc("DefSubclassProc")
	comboCentreCallback   = syscall.NewCallback(comboCentreProc)
	comboCentreSubclassID = uintptr(0x44464343) // "DFCC"
)

// windowPos is the Win32 WINDOWPOS structure.
type windowPos struct {
	hwnd, insertAfter win.HWND
	x, y, cx, cy      int32
	flags             uint32
}

// centreComboBox keeps a combo box vertically centred where the layout puts
// it. walk sizes a combo box from a guess in dialog units and centres that
// height, but Windows keeps the box as tall as its font needs and its top
// where walk put it, so the box sat a few pixels high beside buttons.
func centreComboBox(box *walk.ComboBox) {
	procSetWindowSubclass.Call(uintptr(box.Handle()), comboCentreCallback, comboCentreSubclassID, 0)
}

func comboCentreProc(hwnd win.HWND, msg uint32, wParam, lParam, _, _ uintptr) uintptr {
	if msg == win.WM_WINDOWPOSCHANGING && lParam != 0 {
		pos := (*windowPos)(*(*unsafe.Pointer)(unsafe.Pointer(&lParam)))
		if pos.flags&(win.SWP_NOMOVE|win.SWP_NOSIZE) == 0 {
			var rect win.RECT
			win.GetWindowRect(hwnd, &rect)
			pos.y += centreOffset(pos.cy, rect.Bottom-rect.Top)
		}
	}
	result, _, _ := procDefSubclassProc.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return result
}

// centreOffset is how far down to move a box of the given real height to
// centre it in the height the layout gave it.
func centreOffset(given, real int32) int32 {
	if real <= 0 || given <= real {
		return 0
	}
	return (given - real) / 2
}
