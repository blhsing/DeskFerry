//go:build windows

package sharebanner

import (
	"os"
	"path/filepath"
	"testing"

	"deskferry/internal/screenview"
)

func TestCompactLayoutSizes(t *testing.T) {
	viewing := &banner{dpi: 96, compact: true, view: describe(screenview.SessionState{ClientKind: "viewer", Live: true})}
	l := viewing.computeCompactLayout()
	if l.width != 104 || l.height != 32 {
		t.Fatalf("viewing: %dx%d; want 104x32", l.width, l.height)
	}
	if l.buttons[buttonStopControl].Right != 0 {
		t.Fatal("Stop control is shown without remote control")
	}
	control := &banner{dpi: 96, compact: true, view: describe(screenview.SessionState{ClientKind: "agent", ControlActive: true, Live: true})}
	l = control.computeCompactLayout()
	if l.width != 132 {
		t.Fatalf("control: width %d; want 132", l.width)
	}
	for _, index := range []int{buttonStopControl, buttonStopSharing, buttonToggle} {
		rect := l.buttons[index]
		if rect.Right-rect.Left != 24 || rect.Bottom-rect.Top != 24 || rect.Top != 4 {
			t.Fatalf("button %d is %+v; want 24x24 at 4 from the top", index, rect)
		}
	}
	// At 150% everything scales.
	scaled := &banner{dpi: 144, compact: true, view: viewing.view}
	if l := scaled.computeCompactLayout(); l.height != 48 || l.width != 156 {
		t.Fatalf("at 150%%: %dx%d; want 156x48", l.width, l.height)
	}
}

func TestControlStartingKeepsTheBannerMinimized(t *testing.T) {
	b := &banner{dpi: 96, compact: true, view: describe(screenview.SessionState{ClientKind: "viewer", Live: true}), rendering: true}
	b.pending, b.hasPending = screenview.SessionState{ClientKind: "viewer", Live: true, ControlActive: true}, true
	b.applyPending()
	if !b.compact || !b.view.control {
		t.Fatalf("compact %v control %v; want a compact banner showing remote control", b.compact, b.view.control)
	}
	b.compact = false
	b.pending, b.hasPending = screenview.SessionState{ClientKind: "viewer", Live: true}, true
	b.applyPending()
	if b.compact {
		t.Fatal("control ending minimized the full banner")
	}
}

func TestSettingsKeepMinimizedAndPosition(t *testing.T) {
	path := filepath.Join(t.TempDir(), "share-banner.json")
	saved := settingsPath
	settingsPath = func() string { return path }
	defer func() { settingsPath = saved }()
	if _, _, ok := loadPosition(); ok {
		t.Fatal("a position before any drag")
	}
	saveMinimized(true)
	savePosition(-1200, 340)
	if x, y, ok := loadPosition(); !ok || x != -1200 || y != 340 || !loadMinimized() {
		t.Fatalf("got %d,%d %v minimized %v", x, y, ok, loadMinimized())
	}
	saveMinimized(false)
	if x, y, ok := loadPosition(); !ok || x != -1200 || y != 340 || loadMinimized() {
		t.Fatal("saving the minimized state lost the position")
	}
	// Files from before positions were saved still load.
	if err := os.WriteFile(path, []byte(`{"minimized":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := loadPosition(); ok || !loadMinimized() {
		t.Fatal("an older settings file did not load")
	}
}

func TestSavedPositionOffScreenComesBackOnScreen(t *testing.T) {
	b := &banner{dpi: 96, userMoved: true, anchorX: 1 << 20, anchorY: -(1 << 20)}
	b.layout.width, b.layout.height = 104, 32
	b.clampAnchor()
	rect := b.screenRect()
	work, ok := monitorWorkArea(rect, monitorDefaultToNearest)
	if !ok || rect.Left < work.Left || rect.Right > work.Right || rect.Top < work.Top || rect.Bottom > work.Bottom {
		t.Fatalf("banner %+v is outside the work area %+v", rect, work)
	}
}

func TestMinimizedChoiceIsRemembered(t *testing.T) {
	path := t.TempDir() + `\share-banner.json`
	saved := settingsPath
	settingsPath = func() string { return path }
	defer func() { settingsPath = saved }()
	if loadMinimized() {
		t.Fatal("a missing settings file reads as minimized")
	}
	saveMinimized(true)
	if !loadMinimized() {
		t.Fatal("the minimized choice was not remembered")
	}
	saveMinimized(false)
	if loadMinimized() {
		t.Fatal("expanding again was not remembered")
	}
}
