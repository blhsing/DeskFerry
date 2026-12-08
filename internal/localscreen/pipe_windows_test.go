//go:build windows

package localscreen

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func testPipeName(t *testing.T) string {
	return fmt.Sprintf(`\\.\pipe\DeskFerry-screen-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
}

func TestAuthorize(t *testing.T) {
	for _, test := range []struct {
		name    string
		client  Client
		session uint32
		ok      bool
		allowed bool
	}{
		{"same session", Client{SessionID: 2}, 2, true, true},
		{"other session", Client{SessionID: 3}, 2, true, false},
		{"admin from other session", Client{SessionID: 3, Admin: true}, 2, true, true},
		{"nobody signed in", Client{SessionID: 2}, 0, false, false},
		{"admin while nobody signed in", Client{Admin: true}, 0, false, true},
	} {
		err := Authorize(test.client, test.session, test.ok)
		if (err == nil) != test.allowed {
			t.Errorf("%s: Authorize = %v, want allowed=%t", test.name, err, test.allowed)
		}
	}
}

func TestPipeCarriesBytesAndIdentifiesClient(t *testing.T) {
	name := testPipeName(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	clients := make(chan Client, 2)
	err := Listen(ctx, name, func(conn net.Conn, client Client) {
		defer conn.Close()
		clients <- client
		_ = WriteReply(conn, Reply{OK: true})
		_, _ = io.Copy(conn, conn) // echo
	})
	if err != nil {
		t.Fatal(err)
	}
	// A second server cannot take over the same name.
	if err := Listen(ctx, name, func(net.Conn, Client) {}); err == nil {
		t.Fatal("a second Listen on the same pipe name succeeded")
	}
	var mySession uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &mySession); err != nil {
		t.Fatal(err)
	}
	for round := range 2 {
		conn, err := Dial(ctx, name, false)
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		client := <-clients
		if client.ProcessID != uint32(os.Getpid()) || client.SessionID != mySession || client.User == "" {
			t.Fatalf("client = %+v, want pid %d session %d", client, os.Getpid(), mySession)
		}
		message := []byte("live protocol bytes\n")
		if _, err := conn.Write(message); err != nil {
			t.Fatal(err)
		}
		echoed := make([]byte, len(message))
		if _, err := io.ReadFull(conn, echoed); err != nil || string(echoed) != string(message) {
			t.Fatalf("echo = %q, %v", echoed, err)
		}
		_ = conn.Close()
	}
	// The test pipe is served from this user's session, so a client that
	// insists on the Work service (session 0) refuses it.
	if mySession != 0 {
		if _, err := Dial(ctx, name, true); err == nil {
			t.Fatal("Dial accepted a pipe served outside session 0")
		}
	}
}

func TestDialReportsRefusalAndMissingPipe(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := Dial(ctx, testPipeName(t), false); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing pipe: %v, want ErrUnavailable", err)
	}
	name := testPipeName(t)
	if err := Listen(ctx, name, func(conn net.Conn, _ Client) {
		_ = WriteReply(conn, Reply{Code: "screen_view_off", Error: "screen viewing is off"})
		_ = conn.Close()
	}); err != nil {
		t.Fatal(err)
	}
	_, err := Dial(ctx, name, false)
	var refusal *Error
	if !errors.As(err, &refusal) || refusal.Code != "screen_view_off" {
		t.Fatalf("refusal = %v", err)
	}
}
