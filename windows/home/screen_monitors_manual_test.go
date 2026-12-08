//go:build windows

package homewindows

import (
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"deskferry/internal/screenview"
)

// TestManualSplitAndFullscreen opens the viewer for a destination with
// several monitors, splits it into monitor windows, then goes full screen
// across this PC's monitors with the floating bar, saving a screenshot of
// this PC after each step in DESKFERRY_MANUAL_MONITORS_DIR. It sends no
// input. Set DESKFERRY_MANUAL_MONITORS_DESTINATION to a destination.
func TestManualSplitAndFullscreen(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_MONITORS_DESTINATION")
	dir := os.Getenv("DESKFERRY_MANUAL_MONITORS_DIR")
	if name == "" || dir == "" {
		t.Skip("set DESKFERRY_MANUAL_MONITORS_DESTINATION and DESKFERRY_MANUAL_MONITORS_DIR")
	}
	runtime.LockOSThread()
	activateAppManifest(t)
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := selectDestinationConfig(&cfg, name); err != nil {
		t.Fatal(err)
	}
	viewer := &screenViewer{owner: &clientApp{cfg: cfg}, cfg: cfg, inputs: make(chan screenview.InputEvent, 2048)}
	if err := viewer.createWindow("DeskFerry monitors test"); err != nil {
		t.Fatal(err)
	}
	viewer.mw.Show()
	viewer.start()
	shot := func(name string) {
		if image, err := screenview.CaptureDesktop(); err == nil {
			if file, err := os.Create(filepath.Join(dir, name)); err == nil {
				_ = png.Encode(file, image)
				_ = file.Close()
			}
		}
	}
	describe := func(step string) {
		t.Logf("%s: split=%t mapped=%t main source=%v views=%d bar=%t status=%q", step, viewer.split, viewer.mapped, viewer.mainSource(), len(viewer.views), viewer.bar != nil, viewer.status.Text())
		for _, view := range viewer.views {
			source, dst := view.mapping()
			t.Logf("  view %s at %v shows %v in %v", view.displayID, view.mw.BoundsPixels(), source, dst)
		}
		if viewer.bar != nil {
			t.Logf("  bar at %v", viewer.bar.mw.BoundsPixels())
		}
	}
	steps := []struct {
		after time.Duration
		do    func()
	}{
		{6 * time.Second, func() { describe("start"); viewer.setSplit(true) }},
		{4 * time.Second, func() { describe("split"); shot("1-split.png"); viewer.setSplit(false) }},
		{2 * time.Second, func() { describe("unsplit"); viewer.enterFullscreen() }},
		{4 * time.Second, func() { describe("full screen"); shot("2-fullscreen.png"); viewer.exitFullscreen() }},
		{2 * time.Second, func() { describe("after"); viewer.mw.Close() }},
	}
	var at time.Duration
	for _, step := range steps {
		at += step.after
		do := step.do
		time.AfterFunc(at, func() { viewer.mw.Synchronize(do) })
	}
	viewer.mw.Run()
}
