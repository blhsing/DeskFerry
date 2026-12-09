//go:build windows

package screenview

import (
	"fmt"
	"image"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	gdi32Loop                  = windows.NewLazySystemDLL("gdi32.dll")
	dwmapiLoop                 = windows.NewLazySystemDLL("dwmapi.dll")
	procLoopEnumWindows        = user32.NewProc("EnumWindows")
	procLoopGetPropW           = user32.NewProc("GetPropW")
	procLoopIsWindowVisible    = user32.NewProc("IsWindowVisible")
	procLoopIsIconic           = user32.NewProc("IsIconic")
	procLoopGetWindowRect      = user32.NewProc("GetWindowRect")
	procLoopGetParent          = user32.NewProc("GetParent")
	procLoopGetWindow          = user32.NewProc("GetWindow")
	procLoopDrawTextW          = user32.NewProc("DrawTextW")
	procLoopGlobalGetAtomNameW = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalGetAtomNameW")
	procLoopCreateRectRgn      = gdi32Loop.NewProc("CreateRectRgn")
	procLoopCombineRgn         = gdi32Loop.NewProc("CombineRgn")
	procLoopGetRegionData      = gdi32Loop.NewProc("GetRegionData")
	procLoopDeleteObject       = gdi32Loop.NewProc("DeleteObject")
	procLoopCreateCompatibleDC = gdi32Loop.NewProc("CreateCompatibleDC")
	procLoopDeleteDC           = gdi32Loop.NewProc("DeleteDC")
	procLoopCreateDIBSection   = gdi32Loop.NewProc("CreateDIBSection")
	procLoopSelectObject       = gdi32Loop.NewProc("SelectObject")
	procLoopCreateFontW        = gdi32Loop.NewProc("CreateFontW")
	procLoopSetTextColor       = gdi32Loop.NewProc("SetTextColor")
	procLoopSetBkMode          = gdi32Loop.NewProc("SetBkMode")
	procLoopGdiFlush           = gdi32Loop.NewProc("GdiFlush")
	procLoopDwmGetWindowAttrib = dwmapiLoop.NewProc("DwmGetWindowAttribute")
	loopPropOf, _              = syscall.UTF16PtrFromString(ViewerTagOf)
	loopPropCanvas, _          = syscall.UTF16PtrFromString(ViewerTagCanvas)
	loopEnumMu                 sync.Mutex
	loopEnumFound              []uintptr
	loopEnumCallback           = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		if atom, _, _ := procLoopGetPropW.Call(hwnd, uintptr(unsafe.Pointer(loopPropOf))); atom != 0 {
			loopEnumFound = append(loopEnumFound, hwnd)
		}
		return 1
	})
)

const (
	loopGWHwndPrev  = 3
	loopRgnDiff     = 4
	loopDWMCloaked  = 14
	loopRecheck     = 500 * time.Millisecond
	loopTransparent = 1
)

type loopRect struct{ Left, Top, Right, Bottom int32 }

func (r loopRect) image() image.Rectangle {
	return image.Rect(int(r.Left), int(r.Top), int(r.Right), int(r.Bottom))
}

// loopMaskState is what MaskLoops keeps between frames: the blacked-out
// areas (virtual-screen pixels) found when last checked, the copy it paints,
// and the areas reported last.
type loopMaskState struct {
	mu      sync.Mutex
	checked time.Time
	areas   []image.Rectangle
	buffer  *image.RGBA
	key     string
}

// MaskLoops blacks out this PC's viewers of the PC named viewer.
func (s *liveSource) MaskLoops(viewer string, frame *image.RGBA) (*image.RGBA, bool) {
	if viewer == "" || frame == nil {
		return frame, false
	}
	state := &s.loops
	state.mu.Lock()
	defer state.mu.Unlock()
	if time.Since(state.checked) >= loopRecheck {
		state.checked = time.Now()
		state.areas = loopViewerAreas(viewer)
	}
	origin := currentSharedOrigin()
	var areas []image.Rectangle
	for _, area := range state.areas {
		if area = area.Sub(origin).Intersect(frame.Bounds()); !area.Empty() {
			areas = append(areas, area)
		}
	}
	key := fmt.Sprint(areas)
	changed := key != state.key
	state.key = key
	if len(areas) == 0 {
		return frame, changed
	}
	state.buffer = paintMasks(frame, state.buffer, areas, func(dst *image.RGBA, area image.Rectangle) {
		drawLoopNote(dst, area, loopNote(viewer))
	})
	return state.buffer, changed
}

// loopViewerAreas returns the visible parts (virtual-screen pixels) of the
// pictures of viewer windows tagged with viewer's name.
func loopViewerAreas(viewer string) []image.Rectangle {
	loopEnumMu.Lock()
	loopEnumFound = nil
	procLoopEnumWindows.Call(loopEnumCallback, 0)
	found := loopEnumFound
	loopEnumFound = nil
	loopEnumMu.Unlock()
	var areas []image.Rectangle
	for _, hwnd := range found {
		if !loopShown(hwnd) {
			continue
		}
		atom, _, _ := procLoopGetPropW.Call(hwnd, uintptr(unsafe.Pointer(loopPropOf)))
		name := make([]uint16, 256)
		if n, _, _ := procLoopGlobalGetAtomNameW.Call(atom, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name))); n == 0 || !sameComputer(windows.UTF16ToString(name[:n]), viewer) {
			continue
		}
		canvas, _, _ := procLoopGetPropW.Call(hwnd, uintptr(unsafe.Pointer(loopPropCanvas)))
		if canvas == 0 {
			canvas = hwnd
		}
		areas = append(areas, loopVisibleParts(hwnd, canvas)...)
	}
	return areas
}

// loopShown reports whether a top-level window is on the screen.
func loopShown(hwnd uintptr) bool {
	if visible, _, _ := procLoopIsWindowVisible.Call(hwnd); visible == 0 {
		return false
	}
	if iconic, _, _ := procLoopIsIconic.Call(hwnd); iconic != 0 {
		return false
	}
	var cloaked uint32
	if hr, _, _ := procLoopDwmGetWindowAttrib.Call(hwnd, loopDWMCloaked, uintptr(unsafe.Pointer(&cloaked)), 4); hr == 0 && cloaked != 0 {
		return false
	}
	return true
}

func loopWindowRect(hwnd uintptr) (loopRect, bool) {
	var rect loopRect
	ok, _, _ := procLoopGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rect)))
	return rect, ok != 0
}

// loopVisibleParts returns the part of canvas inside its parents and not
// covered by windows above top, as rectangles.
func loopVisibleParts(top, canvas uintptr) []image.Rectangle {
	rect, ok := loopWindowRect(canvas)
	if !ok {
		return nil
	}
	area := rect.image()
	for parent, _, _ := procLoopGetParent.Call(canvas); parent != 0; parent, _, _ = procLoopGetParent.Call(parent) {
		if outer, ok := loopWindowRect(parent); ok {
			area = area.Intersect(outer.image())
		}
	}
	if area.Empty() {
		return nil
	}
	region, _, _ := procLoopCreateRectRgn.Call(uintptr(area.Min.X), uintptr(area.Min.Y), uintptr(area.Max.X), uintptr(area.Max.Y))
	if region == 0 {
		return []image.Rectangle{area}
	}
	defer procLoopDeleteObject.Call(region)
	for above, _, _ := procLoopGetWindow.Call(top, loopGWHwndPrev); above != 0; above, _, _ = procLoopGetWindow.Call(above, loopGWHwndPrev) {
		if !loopShown(above) {
			continue
		}
		cover, ok := loopWindowRect(above)
		if !ok {
			continue
		}
		hole, _, _ := procLoopCreateRectRgn.Call(uintptr(cover.Left), uintptr(cover.Top), uintptr(cover.Right), uintptr(cover.Bottom))
		if hole != 0 {
			procLoopCombineRgn.Call(region, region, hole, loopRgnDiff)
			procLoopDeleteObject.Call(hole)
		}
	}
	return loopRegionRects(region)
}

// loopRegionRects lists a GDI region's rectangles.
func loopRegionRects(region uintptr) []image.Rectangle {
	size, _, _ := procLoopGetRegionData.Call(region, 0, 0)
	if size < 32 {
		return nil
	}
	data := make([]byte, size)
	if got, _, _ := procLoopGetRegionData.Call(region, size, uintptr(unsafe.Pointer(&data[0]))); got == 0 {
		return nil
	}
	count := int(*(*uint32)(unsafe.Pointer(&data[8])))
	header := int(*(*uint32)(unsafe.Pointer(&data[0])))
	var rects []image.Rectangle
	for index := 0; index < count && header+16*(index+1) <= len(data); index++ {
		rect := *(*loopRect)(unsafe.Pointer(&data[header+16*index]))
		if r := rect.image(); !r.Empty() {
			rects = append(rects, r)
		}
	}
	return rects
}

// drawLoopNote writes note in light grey, centred in area of dst, wrapping
// it to fit; areas too small for it stay plain black.
func drawLoopNote(dst *image.RGBA, area image.Rectangle, note string) {
	px := max(14, min(24, area.Dx()/40))
	width := min(area.Dx()-2*px, 40*px)
	height := min(area.Dy()-2*px, 6*px)
	if width < 10*px || height < 2*px {
		return
	}
	dc, _, _ := procLoopCreateCompatibleDC.Call(0)
	if dc == 0 {
		return
	}
	defer procLoopDeleteDC.Call(dc)
	type bitmapInfo struct {
		Size                   uint32
		Width, Height          int32
		Planes, BitCount       uint16
		Compression, SizeImage uint32
		XPerMeter, YPerMeter   int32
		ClrUsed, ClrImportant  uint32
	}
	info := bitmapInfo{Size: uint32(unsafe.Sizeof(bitmapInfo{})), Width: int32(width), Height: -int32(height), Planes: 1, BitCount: 32}
	var bits unsafe.Pointer
	bitmap, _, _ := procLoopCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bitmap == 0 || bits == nil {
		return
	}
	defer procLoopDeleteObject.Call(bitmap)
	previous, _, _ := procLoopSelectObject.Call(dc, bitmap)
	defer procLoopSelectObject.Call(dc, previous)
	face, _ := syscall.UTF16PtrFromString("Segoe UI")
	font, _, _ := procLoopCreateFontW.Call(uintptr(-int32(px)), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(face)))
	if font != 0 {
		defer procLoopDeleteObject.Call(font)
		oldFont, _, _ := procLoopSelectObject.Call(dc, font)
		defer procLoopSelectObject.Call(dc, oldFont)
	}
	procLoopSetBkMode.Call(dc, loopTransparent)
	procLoopSetTextColor.Call(dc, 0x00D0D0D0)
	text, _ := syscall.UTF16FromString(note)
	const dtCenter, dtWordBreak, dtCalcRect, dtNoPrefix = 0x1, 0x10, 0x400, 0x800
	measure := loopRect{Right: int32(width), Bottom: int32(height)}
	procLoopDrawTextW.Call(dc, uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)-1), uintptr(unsafe.Pointer(&measure)), dtCenter|dtWordBreak|dtNoPrefix|dtCalcRect)
	textHeight := min(int(measure.Bottom), height)
	box := loopRect{Top: int32((height - textHeight) / 2), Right: int32(width), Bottom: int32((height-textHeight)/2 + textHeight)}
	procLoopDrawTextW.Call(dc, uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)-1), uintptr(unsafe.Pointer(&box)), dtCenter|dtWordBreak|dtNoPrefix)
	procLoopGdiFlush.Call()
	pixels := unsafe.Slice((*byte)(bits), width*height*4)
	left := area.Min.X + (area.Dx()-width)/2
	top := area.Min.Y + (area.Dy()-height)/2
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			// Text drawn on black: the brightest channel is its coverage.
			b, g, r := pixels[(y*width+x)*4], pixels[(y*width+x)*4+1], pixels[(y*width+x)*4+2]
			level := max(r, g, b)
			if level == 0 {
				continue
			}
			offset := dst.PixOffset(left+x, top+y)
			dst.Pix[offset], dst.Pix[offset+1], dst.Pix[offset+2] = level, level, level
		}
	}
}
