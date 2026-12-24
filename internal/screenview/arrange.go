package screenview

import "image"

// Gathering windows onto one monitor and matching monitors' resolutions to
// the viewer's own monitors, for viewers that show one Work PC monitor or
// show them full screen.

// Capabilities a Work PC with these features announces; both only when it
// allows remote control.
const (
	// CapabilityGatherWindows: gather_windows moves the windows on the other
	// monitors to one.
	CapabilityGatherWindows = "gather_windows"
	// CapabilityMatchDisplays: match_displays changes monitors' resolutions
	// for as long as control lasts.
	CapabilityMatchDisplays = "match_displays"
)

// GatherResult answers gather_windows.
type GatherResult struct {
	Display string `json:"display"`
	Moved   int    `json:"moved"`
	// Failed counts windows that did not move, such as ones not responding.
	Failed int `json:"failed,omitempty"`
}

// GatherHost is implemented by hosts that can gather windows.
type GatherHost interface {
	// GatherWindows moves every window on another monitor to display.
	GatherWindows(display string) (GatherResult, error)
}

// DisplayTarget asks for a monitor to use a resolution.
type DisplayTarget struct {
	Display string `json:"display"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
}

// How a monitor answered a DisplayTarget.
const (
	// MatchExact: it uses the resolution asked for.
	MatchExact = "exact"
	// MatchSameShape: it does not offer that resolution and uses the largest
	// one of the same shape that fits in it.
	MatchSameShape = "same_shape"
	// MatchNone: it offers neither and keeps its own resolution.
	MatchNone = "none"
	// MatchFailed: Windows refused the change.
	MatchFailed = "failed"
)

// DisplayMatch is a monitor's answer to a DisplayTarget, with the resolution
// it has now.
type DisplayMatch struct {
	Display string `json:"display"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Match   string `json:"match"`
	Error   string `json:"error,omitempty"`
}

// DisplayModeHost is implemented by hosts that can change monitors'
// resolutions for a while.
type DisplayModeHost interface {
	// MatchDisplays gives the monitors in targets the resolution asked for
	// and every other monitor it changed before its own back.
	MatchDisplays(targets []DisplayTarget) ([]DisplayMatch, error)
	// RestoreDisplays gives every changed monitor its own resolution back.
	RestoreDisplays() error
}

// displayMode is a resolution a monitor offers.
type displayMode struct {
	Width, Height, Frequency, BitsPerPixel int
}

// minMatchedWidth and minMatchedHeight keep a match from choosing a tiny
// mode only because its shape fits.
const (
	minMatchedWidth  = 800
	minMatchedHeight = 600
)

// chooseDisplayMode picks the mode of a monitor, whose own mode is own, for
// a wanted resolution: exactly that one, else the largest of the same shape
// that fits in it.
func chooseDisplayMode(modes []displayMode, own displayMode, width, height int) (displayMode, string) {
	better := func(a, b displayMode) bool {
		if a.Width*a.Height != b.Width*b.Height {
			return a.Width*a.Height > b.Width*b.Height
		}
		if (a.BitsPerPixel == own.BitsPerPixel) != (b.BitsPerPixel == own.BitsPerPixel) {
			return a.BitsPerPixel == own.BitsPerPixel
		}
		if (a.Frequency == own.Frequency) != (b.Frequency == own.Frequency) {
			return a.Frequency == own.Frequency
		}
		return a.Frequency > b.Frequency
	}
	var exact, shaped displayMode
	for _, mode := range modes {
		switch {
		case mode.Width == width && mode.Height == height:
			if exact.Width == 0 || better(mode, exact) {
				exact = mode
			}
		case mode.Width <= width && mode.Height <= height && mode.Width >= minMatchedWidth && mode.Height >= minMatchedHeight && sameShape(mode.Width, mode.Height, width, height):
			if shaped.Width == 0 || better(mode, shaped) {
				shaped = mode
			}
		}
	}
	switch {
	case exact.Width != 0:
		return exact, MatchExact
	case shaped.Width != 0:
		return shaped, MatchSameShape
	}
	return own, MatchNone
}

// sameShape compares aspect ratios within one percent (1366x768 is 16:9).
func sameShape(w1, h1, w2, h2 int) bool {
	a, b := int64(w1)*int64(h2), int64(w2)*int64(h1)
	difference := a - b
	if difference < 0 {
		difference = -difference
	}
	return difference*100 <= max(a, b)
}

// fitWindowRect places a window from one monitor's work area on another's:
// the same size when it fits, shrunk to fit when it is resizable, at the
// same relative position, and with its top-left always on the monitor.
func fitWindowRect(window, from, to image.Rectangle, resizable bool) image.Rectangle {
	width, height := window.Dx(), window.Dy()
	if resizable {
		width, height = min(width, to.Dx()), min(height, to.Dy())
	}
	place := func(position, size, fromMin, fromSize, toMin, toSize, newSize int) int {
		room := toSize - newSize
		if room <= 0 {
			return toMin
		}
		free := fromSize - size
		if free <= 0 {
			return toMin + room/2
		}
		offset := min(max(position-fromMin, 0), free)
		return toMin + (offset*room+free/2)/free
	}
	x := place(window.Min.X, window.Dx(), from.Min.X, from.Dx(), to.Min.X, to.Dx(), width)
	y := place(window.Min.Y, window.Dy(), from.Min.Y, from.Dy(), to.Min.Y, to.Dy(), height)
	return image.Rect(x, y, x+width, y+height)
}
