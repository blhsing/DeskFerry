//go:build windows

package homewindows

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"deskferry/internal/clipdata"
	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
	"deskferry/internal/winclip"
)

// TestManualClipboardSyncArrives takes control of a saved destination and
// reports each copy its Work PC pushes for DESKFERRY_MANUAL_CLIP_SECONDS
// (default 60): copy text, cells, an image or files there meanwhile. Set
// DESKFERRY_MANUAL_CLIP_DESTINATION to a destination name; with
// DESKFERRY_MANUAL_CLIP_APPLY=1 each copy is also put on this PC's clipboard.
func TestManualClipboardSyncArrives(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_CLIP_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_CLIP_DESTINATION to watch a destination's copies")
	}
	seconds := 60
	if value, err := strconv.Atoi(os.Getenv("DESKFERRY_MANUAL_CLIP_SECONDS")); err == nil && value > 0 {
		seconds = value
	}
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := selectDestinationConfig(&cfg, name); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds+60)*time.Second)
	defer cancel()
	conn, _, err := dialRelayService(ctx, cfg, tunnel.ServiceScreen)
	if err != nil {
		t.Fatal(err)
	}
	copies := make(chan *clipdata.Data, 8)
	client, err := screenview.StartLive(ctx, conn, screenview.LiveClientOptions{
		ScreenKey: cfg.screenKey(), Client: "viewer", Name: "DeskFerry clipboard check",
		DialClipboard: func(ctx context.Context) (io.ReadWriteCloser, error) {
			conn, _, err := dialRelayService(ctx, cfg, tunnel.ServiceClipboard)
			return conn, err
		},
		OnClipboard: func(data *clipdata.Data) { copies <- data },
		OnClipboardEvent: func(event screenview.ClipboardEvent) {
			switch event.Kind {
			case screenview.ClipboardProgress:
				t.Logf("%s", event.ProgressText())
			default:
				t.Logf("clipboard event %d: %s %v", event.Kind, event.Summary, event.Err)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	t.Logf("clipboard sync capability: %v", client.HasCapability(screenview.CapabilityClipboardSync))
	if err := client.SetControl(ctx, true, false); err != nil {
		t.Fatalf("take control: %v", err)
	}
	defer client.SetControl(context.Background(), false, false)
	// With DESKFERRY_MANUAL_CLIP_SEND set, first send that text and a 30 MB
	// file from this PC, as copying here would.
	if text := os.Getenv("DESKFERRY_MANUAL_CLIP_SEND"); text != "" {
		for deadline := time.Now().Add(20 * time.Second); !client.ClipboardAvailable(); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the clipboard channel did not open")
			}
		}
		big := filepath.Join(t.TempDir(), "from-viewer.bin")
		if err := os.WriteFile(big, make([]byte, 30<<20), 0o644); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		err := client.SendClipboard(ctx, &clipdata.Data{
			Items: []clipdata.Item{{Format: clipdata.Text, Data: []byte(text)}},
			Files: []clipdata.File{{Path: "from-viewer.bin", Source: big, Size: 30 << 20}},
		})
		t.Logf("sent text and a 30 MB file in %s: %v", time.Since(started).Round(time.Millisecond), err)
	}
	deadline := time.After(time.Duration(seconds) * time.Second)
	for {
		select {
		case data := <-copies:
			var formats []string
			for _, item := range data.Items {
				formats = append(formats, item.Format+"="+strconv.Itoa(len(item.Data)))
			}
			for _, file := range data.Files {
				formats = append(formats, "file:"+file.Path+"="+strconv.FormatInt(file.Length(), 10))
			}
			t.Logf("%s: %s (%d bytes) %v omitted %v", time.Now().Format("15:04:05"), data.Summary(), data.Size(), formats, data.Omitted)
			if os.Getenv("DESKFERRY_MANUAL_CLIP_APPLY") == "1" {
				if err := winclip.Write(data, data.FilesDir); err != nil {
					t.Errorf("put on this PC's clipboard: %v", err)
				}
			}
		case <-deadline:
			return
		case <-client.Done():
			t.Fatalf("session ended: %v", client.Err())
		}
	}
}
