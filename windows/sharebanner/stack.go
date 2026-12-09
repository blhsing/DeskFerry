//go:build windows

package sharebanner

import (
	"sort"
	"syscall"
	"time"
	"unsafe"

	"github.com/lxn/win"
)

// Several screen sessions (a person and an AI agent, say) each show their own
// banner, from their own helper process. Banners the user has not moved sit
// side by side in one row centred at the top of the main work area, in the
// order they appeared, wrapping onto further rows when they do not fit; a
// banner the user dragged stays put and the rows keep clear of it. Each
// banner records that order, and whether it was moved, in window properties
// the other banners read, and computes its own place in the same rows, so all
// agree without one process directing the others. A banner that appears,
// closes or changes size asks the others to lay out again at once.

var (
	procFindWindowExW          = user32.NewProc("FindWindowExW")
	procGetPropW               = user32.NewProc("GetPropW")
	procSetPropW               = user32.NewProc("SetPropW")
	procRemovePropW            = user32.NewProc("RemovePropW")
	procRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")

	propOrder = syscall.StringToUTF16Ptr("DeskFerryShareBannerOrder")
	propMoved = syscall.StringToUTF16Ptr("DeskFerryShareBannerMoved")

	// msgRelayout asks a banner to take its place in the rows again.
	msgRelayout = func() uint32 {
		id, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(syscall.StringToUTF16Ptr("DeskFerryShareBannerRelayout"))))
		return uint32(id)
	}()
)

// rowBanner is one banner of the rows: its size, and whether it is the one
// asking for its place.
type rowBanner struct {
	width, height int32
	self          bool
}

// rowPlace returns the centre x and top y of the banner marked self among
// row, laid side by side from top with gap between them and centred in work;
// banners that do not fit the width go on a further row below. A row that
// would overlap a dragged banner (moved) goes below it.
func rowPlace(work win.RECT, top, gap int32, row []rowBanner, moved []win.RECT) (int32, int32) {
	centre := (work.Left + work.Right) / 2
	available := work.Right - work.Left
	y := top
	for start := 0; start < len(row); {
		// The banners of this row: as many as fit, and always at least one.
		end, width, height := start, int32(0), int32(0)
		for end < len(row) {
			next := width + row[end].width
			if end > start {
				next += gap
			}
			if end > start && next > available {
				break
			}
			width, height = next, max(height, row[end].height)
			end++
		}
		left := centre - width/2
		y = clearOf(left, left+width, y, height, gap, moved)
		x := left
		for index := start; index < end; index++ {
			if row[index].self {
				return x + row[index].width/2, y
			}
			x += row[index].width + gap
		}
		y += height + gap
		start = end
	}
	return centre, top
}

// clearOf returns the first top edge at or below y where a band from left to
// right, height high, keeps gap clear of every rectangle in others.
func clearOf(left, right, y, height, gap int32, others []win.RECT) int32 {
	for moved := true; moved; {
		moved = false
		for _, other := range others {
			if other.Left < right && other.Right > left && other.Top < y+height+gap && other.Bottom+gap > y {
				y = other.Bottom + gap
				moved = true
			}
		}
	}
	return y
}

// markOrder records when this banner appeared.
func (b *banner) markOrder() {
	procSetPropW.Call(uintptr(b.hwnd), uintptr(unsafe.Pointer(propOrder)), uintptr(time.Now().UnixNano()))
}

// markMoved records that the user dragged this banner, so unmoved banners keep
// clear of it wherever it is.
func (b *banner) markMoved() {
	procSetPropW.Call(uintptr(b.hwnd), uintptr(unsafe.Pointer(propMoved)), 1)
}

func (b *banner) clearProps() {
	procRemovePropW.Call(uintptr(b.hwnd), uintptr(unsafe.Pointer(propOrder)))
	procRemovePropW.Call(uintptr(b.hwnd), uintptr(unsafe.Pointer(propMoved)))
}

// bannerWindows calls visit for every other visible banner window.
func (b *banner) bannerWindows(visit func(hwnd uintptr)) {
	var previous uintptr
	for {
		hwnd, _, _ := procFindWindowExW.Call(0, previous, uintptr(unsafe.Pointer(classNamePtr)), 0)
		if hwnd == 0 {
			return
		}
		previous = hwnd
		if win.HWND(hwnd) != b.hwnd && win.IsWindowVisible(win.HWND(hwnd)) {
			visit(hwnd)
		}
	}
}

// rowsAndMoved returns the banners of the rows in the order they appeared,
// this one included, and the rectangles of the banners the user dragged.
func (b *banner) rowsAndMoved() ([]rowBanner, []win.RECT) {
	type entry struct {
		order, hwnd uintptr
		banner      rowBanner
	}
	mine, _, _ := procGetPropW.Call(uintptr(b.hwnd), uintptr(unsafe.Pointer(propOrder)))
	entries := []entry{{order: mine, hwnd: uintptr(b.hwnd), banner: rowBanner{width: b.layout.width, height: b.layout.height, self: true}}}
	var moved []win.RECT
	b.bannerWindows(func(hwnd uintptr) {
		var rect win.RECT
		if !win.GetWindowRect(win.HWND(hwnd), &rect) {
			return
		}
		if dragged, _, _ := procGetPropW.Call(hwnd, uintptr(unsafe.Pointer(propMoved))); dragged != 0 {
			moved = append(moved, rect)
			return
		}
		order, _, _ := procGetPropW.Call(hwnd, uintptr(unsafe.Pointer(propOrder)))
		if order == 0 {
			return
		}
		entries = append(entries, entry{order: order, hwnd: hwnd, banner: rowBanner{width: rect.Right - rect.Left, height: rect.Bottom - rect.Top}})
	})
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].order != entries[j].order {
			return entries[i].order < entries[j].order
		}
		return entries[i].hwnd < entries[j].hwnd
	})
	row := make([]rowBanner, len(entries))
	for index, entry := range entries {
		row[index] = entry.banner
	}
	return row, moved
}

// hasOtherBanners reports whether another banner is showing.
func (b *banner) hasOtherBanners() bool {
	found := false
	b.bannerWindows(func(uintptr) { found = true })
	return found
}

// relayoutOthers asks every other banner to take its place again.
func (b *banner) relayoutOthers() {
	b.bannerWindows(func(hwnd uintptr) { win.PostMessage(win.HWND(hwnd), msgRelayout, 0, 0) })
}

// restack moves a banner the user has not moved to its place in the rows,
// for example towards the centre after a banner beside it closed.
func (b *banner) restack() {
	if b.userMoved || b.dragging {
		return
	}
	oldX, oldY := b.anchorX, b.anchorY
	b.clampAnchor()
	if b.anchorX != oldX || b.anchorY != oldY {
		x, y := b.origin()
		win.SetWindowPos(b.hwnd, 0, x, y, 0, 0, win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_NOACTIVATE)
	}
}
