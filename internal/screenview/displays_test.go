package screenview

import (
	"bytes"
	"context"
	"image"
	"net"
	"sync"
	"testing"
	"time"
)

func TestDisplayAreaAndIDs(t *testing.T) {
	displays := []Display{
		{ID: `\.\DISPLAY1`, Name: "Display 1", X: 0, Y: 0, Width: 1920, Height: 1080, Primary: true},
		{ID: `\.\DISPLAY2`, Name: "Display 2", X: -1280, Y: 200, Width: 1280, Height: 1024},
	}
	if got, want := displayArea(displays, DisplayAll), image.Rect(-1280, 0, 1920, 1224); got != want {
		t.Fatalf("all = %v, want %v", got, want)
	}
	if got := displayArea(displays, `\.\DISPLAY2`); got != image.Rect(-1280, 200, 0, 1224) {
		t.Fatalf("display 2 = %v", got)
	}
	if got := normalizeDisplayID(displays, `\.\display2`); got != `\.\DISPLAY2` {
		t.Fatalf("case-insensitive id = %q", got)
	}
	for _, id := range []string{"", "all", `\.\DISPLAY9`} {
		if got := normalizeDisplayID(displays, id); got != DisplayAll {
			t.Fatalf("%q = %q, want all", id, got)
		}
	}
	if got := DisplayLabel(displays[0]); got != "Display 1 (main) 1920×1080" {
		t.Fatalf("label %q", got)
	}
}

// displaySource shares two 200x130 monitors side by side, as a Work PC
// with two screens does.
type displaySource struct {
	mu      sync.Mutex
	display string
	fake    *fakeSource
}

var twoDisplays = []Display{
	{ID: "A", Name: "Display 1", Width: 200, Height: 130, Primary: true},
	{ID: "B", Name: "Display 2", X: 200, Width: 200, Height: 130},
}

func (s *displaySource) Displays() []Display { return twoDisplays }
func (s *displaySource) Display() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.display
}
func (s *displaySource) SelectDisplay(id string) error {
	s.mu.Lock()
	s.display = normalizeDisplayID(twoDisplays, id)
	s.mu.Unlock()
	return nil
}
func (s *displaySource) Next(timeout time.Duration) (*image.RGBA, bool, error) {
	frame, changed, err := s.fake.Next(timeout)
	if err != nil {
		return nil, false, err
	}
	area := displayArea(twoDisplays, s.Display())
	out := image.NewRGBA(image.Rect(0, 0, area.Dx(), area.Dy()))
	copy(out.Pix, frame.Pix[:min(len(frame.Pix), len(out.Pix))])
	return out, changed, nil
}
func (s *displaySource) Cursor() CursorState { return CursorState{} }
func (s *displaySource) Method() string      { return "fake" }
func (s *displaySource) Close()              {}

type caretHost struct{ fakeHost }

func (h *caretHost) Caret() ([4]int, string, bool, error) {
	return [4]int{40, 50, 2, 18}, "win32", true, nil
}

func TestLiveSessionChoosesDisplaysAndFindsTheCaret(t *testing.T) {
	serverSide, clientSide := net.Pipe()
	source := &displaySource{display: DisplayAll, fake: newFakeSource(400, 130)}
	host := &caretHost{}
	go func() {
		line, err := readLine(serverSide, 1<<20)
		if err != nil {
			return
		}
		request, err := ReadRequest(bytes.NewReader(line))
		if err != nil {
			return
		}
		_ = ServeLive(context.Background(), serverSide, request, LiveServerOptions{ScreenKey: DeriveScreenKey("room", "secret"), ControlAllowed: true, Source: source, Host: host, Version: "test", Logf: t.Logf})
		_ = serverSide.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := StartLive(ctx, clientSide, LiveClientOptions{ScreenKey: DeriveScreenKey("room", "secret"), Client: "viewer", Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if !client.HasCapability(CapabilityDisplays) || !client.HasCapability(CapabilityCaret) {
		t.Fatalf("capabilities %v", client.Hello().Capabilities)
	}
	displays, shared := client.Displays()
	if len(displays) != 2 || shared != DisplayAll || client.Hello().Width != 400 {
		t.Fatalf("hello displays %v shared %q width %d", displays, shared, client.Hello().Width)
	}
	got, err := client.SetDisplay(ctx, "b")
	if err != nil || got != "B" {
		t.Fatalf("choose display 2: %q %v", got, err)
	}
	// The next frames are that monitor's size.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if frame, _, _ := client.Snapshot(); frame != nil && frame.Bounds().Dx() == 200 {
			break
		}
		if time.Now().After(deadline) {
			frame, _, _ := client.Snapshot()
			t.Fatalf("frame is %v after choosing one monitor", frame.Bounds())
		}
		source.fake.paint(image.Rect(0, 0, 10, 10), source.fake.frame.RGBAAt(5, 5))
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := client.Call(ctx, Command{Cmd: "status"}); err != nil {
		t.Fatal(err)
	}
	if status := client.Status(); status.Display != "B" || len(status.Displays) != 2 {
		t.Fatalf("status display %q displays %d", status.Display, len(status.Displays))
	}
	rect, err := client.Caret(ctx)
	if err != nil || rect == nil || *rect != [4]int{40, 50, 2, 18} {
		t.Fatalf("caret %v %v", rect, err)
	}
}
