//go:build windows

package screenview

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestManualSharesEachDisplay lists this PC's monitors and captures every
// one of them at once and each alone, as a live session does, saving PNGs
// in DESKFERRY_MANUAL_DISPLAYS (a folder).
func TestManualSharesEachDisplay(t *testing.T) {
	dir := os.Getenv("DESKFERRY_MANUAL_DISPLAYS")
	if dir == "" {
		t.Skip("set DESKFERRY_MANUAL_DISPLAYS to a folder for the captures")
	}
	enablePhysicalDesktopCoordinates()
	source := NewLiveSource().(*liveSource)
	defer source.Close()
	displays := source.Displays()
	for _, display := range displays {
		t.Logf("%s id=%s at %d,%d", DisplayLabel(display), display.ID, display.X, display.Y)
	}
	choices := []string{DisplayAll}
	for _, display := range displays {
		choices = append(choices, display.ID)
	}
	for n, choice := range choices {
		if err := source.SelectDisplay(choice); err != nil {
			t.Fatal(err)
		}
		img, _, err := source.Next(500 * time.Millisecond)
		if err != nil {
			t.Fatalf("%s: %v", choice, err)
		}
		want := displayArea(displays, source.Display())
		t.Logf("%s: frame %v (area %v) via %s, pointer at %v", choice, img.Bounds().Size(), want, source.Method(), source.Cursor())
		if img.Bounds().Size() != want.Size() {
			t.Errorf("%s: frame %v, want %v", choice, img.Bounds().Size(), want.Size())
		}
		file, err := os.Create(filepath.Join(dir, "display-"+itoa(n)+".png"))
		if err != nil {
			t.Fatal(err)
		}
		_ = png.Encode(file, img)
		file.Close()
	}
	host := NewLiveHost().(*liveHost)
	rect, caretSource, ok, err := host.Caret()
	t.Logf("caret: %v from %q ok=%v err=%v", rect, caretSource, ok, err)
}
