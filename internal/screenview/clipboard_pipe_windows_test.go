//go:build windows

package screenview

import (
	"bytes"
	"io"
	"testing"
	"time"
)

func TestClipboardPipesCarryBothWays(t *testing.T) {
	token := newClipboardToken()
	served := make(chan []byte, 2)
	stop, err := ListenClipboardPipes(token, func(rw io.ReadWriteCloser) {
		defer rw.Close()
		buf := make([]byte, 5)
		if _, err := io.ReadFull(rw, buf); err != nil {
			return
		}
		served <- buf
		_, _ = rw.Write(bytes.ToUpper(buf))
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for round := range 2 { // a second channel after the first one ends
		conn, err := DialClipboardPipes(token)
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if _, err := conn.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		reply := make([]byte, 5)
		if _, err := io.ReadFull(conn, reply); err != nil || string(reply) != "HELLO" {
			t.Fatalf("round %d reply %q, %v", round, reply, err)
		}
		select {
		case got := <-served:
			if string(got) != "hello" {
				t.Fatalf("served %q", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("not served")
		}
		conn.Close()
	}
	if _, err := DialClipboardPipes(newClipboardToken()); err == nil {
		t.Fatal("a pipe for an unknown session opened")
	}
	if _, err := DialClipboardPipes(`..\x`); err == nil {
		t.Fatal("an invalid token was accepted")
	}
}
