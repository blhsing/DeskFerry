//go:build windows

package screenview

import (
	"image"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW     = user32.NewProc("GetMonitorInfoW")
	procGetSystemMetricsDS  = user32.NewProc("GetSystemMetrics")
)

type monitorInfoEx struct {
	Size    uint32
	Monitor struct{ Left, Top, Right, Bottom int32 }
	Work    struct{ Left, Top, Right, Bottom int32 }
	Flags   uint32
	Device  [32]uint16
}

const monitorInfoPrimary = 1

// The monitor callback is registered once: Go allows only about 2000
// callbacks per process, and one per listing crashed the capture helper
// after about an hour of sharing. enumerateMu guards enumerated, which the
// callback fills during one listing.
var (
	enumerateMu       sync.Mutex
	enumerated        []Display
	enumerateCallback = syscall.NewCallback(func(monitor, dc, rect, data uintptr) uintptr {
		info := monitorInfoEx{Size: uint32(unsafe.Sizeof(monitorInfoEx{}))}
		if ok, _, _ := procGetMonitorInfoW.Call(monitor, uintptr(unsafe.Pointer(&info))); ok == 0 {
			return 1
		}
		device := windows.UTF16ToString(info.Device[:])
		enumerated = append(enumerated, Display{
			ID:      device,
			Name:    displayName(device, len(enumerated)+1),
			X:       int(info.Monitor.Left),
			Y:       int(info.Monitor.Top),
			Width:   int(info.Monitor.Right - info.Monitor.Left),
			Height:  int(info.Monitor.Bottom - info.Monitor.Top),
			Primary: info.Flags&monitorInfoPrimary != 0,
		})
		return 1
	})
)

// enumerateDisplays lists the monitors in physical pixels (the capture helper
// is per-monitor DPI aware), the main one first, then left to right.
func enumerateDisplays() []Display {
	enumerateMu.Lock()
	enumerated = nil
	procEnumDisplayMonitors.Call(0, 0, enumerateCallback, 0)
	displays := enumerated
	enumerated = nil
	enumerateMu.Unlock()
	sort.SliceStable(displays, func(i, j int) bool {
		if displays[i].Primary != displays[j].Primary {
			return displays[i].Primary
		}
		if displays[i].X != displays[j].X {
			return displays[i].X < displays[j].X
		}
		return displays[i].Y < displays[j].Y
	})
	return displays
}

// displayName turns \\.\DISPLAY2 into "Display 2".
func displayName(device string, fallback int) string {
	if index := strings.LastIndex(strings.ToUpper(device), "DISPLAY"); index >= 0 {
		if number := strings.TrimSpace(device[index+len("DISPLAY"):]); number != "" {
			return "Display " + number
		}
	}
	return "Display " + itoa(fallback)
}

// sharedOrigin is the virtual-screen point at frame (0,0) of the frame last
// delivered; input, the pointer and UI rectangles are translated by it. A
// capture helper serves one session, so one value serves all.
var sharedOrigin atomic.Pointer[image.Point]

func setSharedOrigin(point image.Point) { sharedOrigin.Store(&point) }

func currentSharedOrigin() image.Point {
	if point := sharedOrigin.Load(); point != nil {
		return *point
	}
	return image.Point{}
}

// virtualScreen is the bounding box of every monitor.
func virtualScreen() image.Rectangle {
	metric := func(index uintptr) int {
		value, _, _ := procGetSystemMetricsDS.Call(index)
		return int(int32(value))
	}
	const smXVirtual, smYVirtual, smCXVirtual, smCYVirtual = 76, 77, 78, 79
	x, y := metric(smXVirtual), metric(smYVirtual)
	return image.Rect(x, y, x+metric(smCXVirtual), y+metric(smCYVirtual))
}

// LocalDisplays lists this PC's monitors, as enumerateDisplays does for a
// Work PC: physical pixels for a per-monitor DPI aware program, the main one
// first, then left to right.
func LocalDisplays() []Display { return enumerateDisplays() }
