package screenview

import (
	"image"
	"strings"
)

// A Work PC with several monitors shares them all by default, arranged as in
// Windows' display settings, or any one of them; a viewer chooses with the
// "display" command. Frames, input, the pointer, UI Automation rectangles
// and the caret are all in the pixels of the shared area, whose top-left is
// frame (0,0).

// DisplayAll shares every monitor at once.
const DisplayAll = "all"

// Display is one monitor of the Work PC, in physical pixels of the Windows
// virtual screen.
type Display struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Primary bool   `json:"primary,omitempty"`
}

// Rect is the monitor's area in the virtual screen.
func (d Display) Rect() image.Rectangle {
	return image.Rect(d.X, d.Y, d.X+d.Width, d.Y+d.Height)
}

// DisplaySource is implemented by sources that can share any monitor.
type DisplaySource interface {
	// Displays lists the monitors, the main one first.
	Displays() []Display
	// Display is the shared monitor's ID, or DisplayAll.
	Display() string
	// SelectDisplay shares a monitor by ID, or all of them for DisplayAll
	// or "".
	SelectDisplay(id string) error
}

// displayArea returns the area to share: the chosen monitor, or every
// monitor's bounding box for DisplayAll or a monitor no longer attached.
func displayArea(displays []Display, id string) image.Rectangle {
	var all image.Rectangle
	for _, display := range displays {
		if display.ID == id {
			return display.Rect()
		}
		all = all.Union(display.Rect())
	}
	return all
}

// normalizeDisplayID maps "" and unknown IDs to DisplayAll.
func normalizeDisplayID(displays []Display, id string) string {
	id = strings.TrimSpace(id)
	for _, display := range displays {
		if strings.EqualFold(display.ID, id) {
			return display.ID
		}
	}
	return DisplayAll
}

// DisplayLabel names a monitor for people, such as "Display 2". Lists show
// it without the resolution to stay narrow.
func DisplayLabel(display Display) string {
	return display.Name
}

// DisplayLabelWithSize adds the resolution, such as "Display 2 2560×1440".
func DisplayLabelWithSize(display Display) string {
	return display.Name + " " + itoa(display.Width) + "×" + itoa(display.Height)
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	var digits [20]byte
	i := len(digits)
	for value > 0 {
		i--
		digits[i] = byte('0' + value%10)
		value /= 10
	}
	if negative {
		i--
		digits[i] = '-'
	}
	return string(digits[i:])
}

// Capabilities a Work PC that shares any monitor, and can locate the text
// cursor, announces.
const (
	CapabilityDisplays = "displays"
	CapabilityCaret    = "caret"
)
