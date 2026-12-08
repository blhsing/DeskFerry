//go:build windows

package homewindows

import (
	"context"
	"net"
	"testing"
	"time"
)

// TestClipboardChannelStaysOpenAfterConnecting: a connection that closes
// when its context ends (as relay connections do) must stay open after
// dialClipboardChannel returns, until it is closed itself.
func TestClipboardChannelStaysOpenAfterConnecting(t *testing.T) {
	var server net.Conn
	conn, err := dialClipboardChannel(context.Background(), func(ctx context.Context) (net.Conn, error) {
		client, peer := net.Pipe()
		server = peer
		go func() {
			<-ctx.Done()
			_ = client.Close()
		}()
		return client, nil
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = server.Write([]byte("x")) }()
	time.Sleep(50 * time.Millisecond)
	buf := make([]byte, 1)
	if _, err := conn.Read(buf); err != nil {
		t.Fatalf("the channel closed after connecting: %v", err)
	}
	_ = conn.Close()
	// Closing it ends its context too.
	if _, err := server.Write([]byte("y")); err == nil {
		t.Fatal("the connection is still open after Close")
	}
}

func TestClipboardChannelGivesUpConnecting(t *testing.T) {
	_, err := dialClipboardChannel(context.Background(), func(ctx context.Context) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}, 50*time.Millisecond)
	if err == nil {
		t.Fatal("dial never gave up")
	}
}
