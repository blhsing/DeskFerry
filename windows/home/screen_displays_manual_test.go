//go:build windows

package homewindows

import (
	"context"
	"os"
	"testing"
	"time"

	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
)

// TestManualDisplaysLive views a saved destination, lists its monitors,
// shares each one and then all of them, checks the frame size follows, and
// asks for the text cursor. It sends no input. Set
// DESKFERRY_MANUAL_DISPLAY_DESTINATION to a destination.
func TestManualDisplaysLive(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_DISPLAY_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_DISPLAY_DESTINATION to view a destination")
	}
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := selectDestinationConfig(&cfg, name); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn, _, err := dialRelayService(ctx, cfg, tunnel.ServiceScreen)
	if err != nil {
		t.Fatal(err)
	}
	client, err := screenview.StartLive(ctx, conn, screenview.LiveClientOptions{ScreenKey: cfg.screenKey(), Client: "viewer", Name: "DeskFerry display check"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	t.Logf("Work PC %s; capabilities %v", client.Hello().Version, client.Hello().Capabilities)
	displays, shared := client.Displays()
	for _, display := range displays {
		t.Logf("  %s id=%s at %d,%d", screenview.DisplayLabel(display), display.ID, display.X, display.Y)
	}
	t.Logf("shared %q, first frame %dx%d", shared, client.Hello().Width, client.Hello().Height)
	waitSize := func(width, height int) {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if frame, _, _ := client.Snapshot(); frame != nil && frame.Bounds().Dx() == width && frame.Bounds().Dy() == height {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		frame, _, _ := client.Snapshot()
		t.Errorf("frame %v, want %dx%d", frame.Bounds(), width, height)
	}
	choices := append([]screenview.Display(nil), displays...)
	choices = append(choices, screenview.Display{ID: screenview.DisplayAll})
	for _, display := range choices {
		got, err := client.SetDisplay(ctx, display.ID)
		if err != nil {
			t.Fatalf("share %s: %v", display.ID, err)
		}
		width, height := display.Width, display.Height
		if display.ID == screenview.DisplayAll {
			var area [4]int
			for i, d := range displays {
				if i == 0 || d.X < area[0] {
					area[0] = d.X
				}
				if i == 0 || d.Y < area[1] {
					area[1] = d.Y
				}
				area[2] = max(area[2], d.X+d.Width)
				area[3] = max(area[3], d.Y+d.Height)
			}
			width, height = area[2]-area[0], area[3]-area[1]
		}
		waitSize(width, height)
		time.Sleep(700 * time.Millisecond) // the pointer record follows the frame
		t.Logf("shared %s: frame %dx%d, pointer %v", got, width, height, [2]int{client.Cursor().X, client.Cursor().Y})
		rect, err := client.Caret(ctx)
		if err != nil {
			t.Errorf("caret: %v", err)
		} else if rect != nil {
			t.Logf("  text cursor at %v", *rect)
		} else {
			t.Logf("  no text cursor")
		}
	}
}
