//go:build windows

package homewindows

import (
	"image"
	"testing"

	"github.com/lxn/walk"

	"deskferry/internal/screenview"
)

var (
	workTwo = []screenview.Display{
		{ID: "W1", Name: "Display 1", X: 0, Y: 0, Width: 2880, Height: 1800, Primary: true},
		{ID: "W2", Name: "Display 2", X: 1, Y: -2160, Width: 3840, Height: 2160},
	}
	localTwo = []screenview.Display{
		{ID: "L1", Name: "Display 1", Width: 1920, Height: 1080, Primary: true},
		{ID: "L2", Name: "Display 2", X: 1920, Width: 1920, Height: 1080},
	}
)

func TestDisplayFrameRectPlacesEachMonitor(t *testing.T) {
	frame := image.Rect(0, 0, 3841, 3960) // both monitors' bounding box
	if got := displayFrameRect(workTwo, screenview.DisplayAll, "W1", frame); got != image.Rect(0, 2160, 2880, 3960) {
		t.Fatalf("W1 = %v", got)
	}
	if got := displayFrameRect(workTwo, screenview.DisplayAll, "w2", frame); got != image.Rect(1, 0, 3841, 2160) {
		t.Fatalf("W2 = %v", got)
	}
	// Sharing one monitor: the frame is that monitor.
	if got := displayFrameRect(workTwo, "W2", "W1", image.Rect(0, 0, 3840, 2160)); got != image.Rect(0, 0, 3840, 2160) {
		t.Fatalf("one shared = %v", got)
	}
}

func TestMapToFrameAndFit(t *testing.T) {
	source := image.Rect(0, 2160, 2880, 3960)
	dst := fitRect(source.Size(), 1920, 1080) // letterboxed
	if dst != image.Rect(96, 0, 1824, 1080) {
		t.Fatalf("fit = %v", dst)
	}
	if x, y := mapToFrame(96, 0, source, dst); x != 0 || y != 2160 {
		t.Fatalf("top-left = %d,%d", x, y)
	}
	if x, y := mapToFrame(1823, 1079, source, dst); x != 2878 || y != 3958 {
		t.Fatalf("bottom-right = %d,%d", x, y)
	}
	// The black bars map to the picture's edge.
	if x, _ := mapToFrame(10, 500, source, dst); x != 0 {
		t.Fatalf("left bar = %d", x)
	}
}

func TestFullscreenAssignments(t *testing.T) {
	got := defaultAssignments(localTwo, workTwo, "")
	if got[0].Remote != "W1" || got[1].Remote != "W2" {
		t.Fatalf("pairs = %+v", got)
	}
	// One local monitor shows what the window shows.
	if got := defaultAssignments(localTwo[:1], workTwo, "W2"); got[0].Remote != "W2" {
		t.Fatalf("one local = %+v", got)
	}
	if got := defaultAssignments(localTwo, nil, ""); got[0].Remote != screenview.DisplayAll || got[1].Remote != "" {
		t.Fatalf("older Work PC = %+v", got)
	}
	// Saved choices apply; a gone Work PC monitor falls back to the default.
	saved := []fullscreenAssignment{{Local: "L1", Remote: "W2"}, {Local: "L2", Remote: "W9"}}
	got = resolveAssignments(localTwo, workTwo, "", saved)
	if got[0].Remote != "W2" || got[1].Remote != "W2" {
		t.Fatalf("resolved = %+v", got)
	}
	saved = []fullscreenAssignment{{Local: "L1", Remote: "W1"}, {Local: "L2", Remote: ""}}
	if got := resolveAssignments(localTwo, workTwo, "", saved); got[0].Remote != "W1" || got[1].Remote != "" {
		t.Fatalf("nothing on L2 = %+v", got)
	}
	// A map showing nothing anywhere, as 0.21.0 and 0.21.1 saved, means the
	// default: main on main, then in order.
	saved = []fullscreenAssignment{{Local: "L1", Remote: ""}, {Local: "L2", Remote: ""}}
	if got := resolveAssignments(localTwo, workTwo, "", saved); got[0].Remote != "W1" || got[1].Remote != "W2" {
		t.Fatalf("all nothing = %+v", got)
	}
}

func TestBarStartsAtTopCentre(t *testing.T) {
	x, y := barPosition(walk.Rectangle{X: 1920, Y: 0, Width: 1920, Height: 1080}, 500, 12)
	if x != 1920+710 || y != 12 {
		t.Fatalf("bar at %d,%d", x, y)
	}
}

func TestSingleDisplayChoice(t *testing.T) {
	remotes := []screenview.Display{{ID: `\.\DISPLAY1`}, {ID: `\.\DISPLAY2`}}
	for _, test := range []struct{ chosen, want string }{
		{screenview.DisplayAll, ""},
		{"", ""},
		{`\.\display2`, `\.\DISPLAY2`},
		{`\.\DISPLAY9`, ""},
	} {
		if got := singleDisplayChoice(remotes, test.chosen); got != test.want {
			t.Errorf("singleDisplayChoice(%q) = %q, want %q", test.chosen, got, test.want)
		}
	}
	if got := singleDisplayChoice(remotes[:1], `\.\DISPLAY1`); got != "" {
		t.Errorf("one Work PC monitor: got %q, want All monitors", got)
	}
}

func TestLocalMonitorFor(t *testing.T) {
	locals := []screenview.Display{{X: 0, Y: 0, Width: 1920, Height: 1080}, {X: 1920, Y: 0, Width: 1920, Height: 1080}}
	for _, test := range []struct {
		window walk.Rectangle
		want   int
	}{
		{walk.Rectangle{X: 100, Y: 100, Width: 800, Height: 600}, 0},
		{walk.Rectangle{X: 1700, Y: 100, Width: 800, Height: 600}, 1},
		{walk.Rectangle{X: 1200, Y: 100, Width: 800, Height: 600}, 0},
		{walk.Rectangle{X: -5000, Y: 100, Width: 800, Height: 600}, 0},
	} {
		if got := localMonitorFor(locals, test.window); got != test.want {
			t.Errorf("localMonitorFor(%v) = %d, want %d", test.window, got, test.want)
		}
	}
}

func TestGripDotsAreCentred(t *testing.T) {
	for _, dpi := range []int{96, 144, 192} {
		bounds := walk.Rectangle{Width: 20 * dpi / 96, Height: 32 * dpi / 96}
		dots := gripDots(bounds, dpi)
		if len(dots) != 10 {
			t.Fatalf("%d dots", len(dots))
		}
		first, last := dots[0], dots[len(dots)-1]
		top, bottom := first.Y, bounds.Height-(last.Y+last.Height)
		left, right := first.X, bounds.Width-(last.X+last.Width)
		if top-bottom > 1 || bottom-top > 1 || left-right > 1 || right-left > 1 {
			t.Errorf("at %d DPI the dots are off centre: %d above, %d below, %d left, %d right", dpi, top, bottom, left, right)
		}
	}
}

func TestPictureMargins(t *testing.T) {
	if left, top := pictureMargins(1284, 685, 665, 685, 96); left != 309 || top != 0 {
		t.Fatalf("margins = %d, %d", left, top)
	}
	if left, top := pictureMargins(2568, 1370, 1330, 1370, 192); left != 309 || top != 0 {
		t.Fatalf("margins at 192 DPI = %d, %d", left, top)
	}
	if left, top := pictureMargins(800, 600, 1600, 900, 96); left != 0 || top != 0 {
		t.Fatalf("a picture larger than the area got margins %d, %d", left, top)
	}
}
