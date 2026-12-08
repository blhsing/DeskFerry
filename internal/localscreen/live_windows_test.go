//go:build windows

package localscreen

import (
	"bufio"
	"bytes"
	"context"
	"image"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"deskferry/internal/screenview"
)

type pipeTestSource struct {
	frame *image.RGBA
	once  sync.Once
}

func (s *pipeTestSource) Next(timeout time.Duration) (*image.RGBA, bool, error) {
	changed := false
	s.once.Do(func() { changed = true })
	if !changed {
		time.Sleep(min(timeout, 5*time.Millisecond))
	}
	return s.frame, changed, nil
}
func (s *pipeTestSource) Cursor() screenview.CursorState { return screenview.CursorState{} }
func (s *pipeTestSource) Method() string                 { return "test" }
func (s *pipeTestSource) Close()                         {}

// pipeTestHost implements the host calls a view-only session makes; the
// embedded interface covers the rest.
type pipeTestHost struct{ screenview.LiveHost }

func (pipeTestHost) ReleaseAll()                     {}
func (pipeTestHost) LastHumanInput() time.Time       { return time.Time{} }
func (pipeTestHost) Desktop() (string, bool, string) { return "Default", false, "" }

// TestLiveSessionOverPipe runs the live screen protocol over the local pipe
// the way the Work service serves it, so the overlapped pipe handles carry
// the end-to-end encrypted session.
func TestLiveSessionOverPipe(t *testing.T) {
	name := testPipeName(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	key := screenview.DeriveScreenKey("room", "secret")
	frame := image.NewRGBA(image.Rect(0, 0, 640, 360))
	for i := range frame.Pix {
		frame.Pix[i] = 200
	}
	err := Listen(ctx, name, func(conn net.Conn, _ Client) {
		defer conn.Close()
		if err := WriteReply(conn, Reply{OK: true}); err != nil {
			return
		}
		reader := bufio.NewReader(conn)
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		request, err := screenview.ReadRequest(bytes.NewReader(line))
		if err != nil {
			return
		}
		_ = screenview.ServeLive(ctx, struct {
			io.Reader
			io.Writer
		}{reader, conn}, request, screenview.LiveServerOptions{ScreenKey: key, Source: &pipeTestSource{frame: frame}, Host: pipeTestHost{}, Logf: t.Logf})
	})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := Dial(ctx, name, false)
	if err != nil {
		t.Fatal(err)
	}
	client, err := screenview.StartLive(ctx, conn, screenview.LiveClientOptions{ScreenKey: key, Client: "agent", Name: "pipe test"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if snapshot, _, _ := client.Snapshot(); snapshot != nil {
			if snapshot.Bounds().Dx() != 640 || snapshot.Bounds().Dy() != 360 {
				t.Fatalf("frame = %v", snapshot.Bounds())
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no frame arrived over the pipe")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// A client with the wrong room password cannot use the session.
	wrong, err := Dial(ctx, name, false)
	if err != nil {
		t.Fatal(err)
	}
	if bad, err := screenview.StartLive(ctx, wrong, screenview.LiveClientOptions{ScreenKey: screenview.DeriveScreenKey("room", "guess"), Client: "agent"}); err == nil {
		bad.Close()
		t.Fatal("a session with the wrong screen key started")
	}
}
