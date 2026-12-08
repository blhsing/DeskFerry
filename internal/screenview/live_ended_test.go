package screenview

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

// TestStopSharingTellsTheViewer checks that stopping from the Work PC's
// banner tells the viewer why before the session ends, so it does not
// reconnect, while a plain drop does not look like that.
func TestStopSharingTellsTheViewer(t *testing.T) {
	serverSide, clientSide := net.Pipe()
	key := DeriveScreenKey("room", "secret")
	stop := make(chan struct{})
	served := make(chan error, 1)
	go func() {
		line, err := readLine(serverSide, 1<<20)
		if err != nil {
			served <- err
			return
		}
		request, err := ReadRequest(bytes.NewReader(line))
		if err != nil {
			served <- err
			return
		}
		served <- ServeLive(context.Background(), serverSide, request, LiveServerOptions{
			ScreenKey: key, ControlAllowed: true, Source: newFakeSource(200, 130), Host: &fakeHost{}, Logf: t.Logf,
			StopSharing: stop,
		})
		_ = serverSide.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := StartLive(ctx, clientSide, LiveClientOptions{ScreenKey: key, Client: "viewer", Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	time.Sleep(200 * time.Millisecond) // let frames flow, so the notice queues behind them
	close(stop)
	select {
	case <-client.Done():
	case <-ctx.Done():
		t.Fatal("the session did not end after Stop sharing")
	}
	if !EndedByWorkPC(client.Err()) {
		t.Fatalf("client error %v does not say the Work PC ended the session", client.Err())
	}
	var ended *EndedError
	if !errors.As(client.Err(), &ended) || ended.Reason != EndedStoppedAtWorkPC {
		t.Fatalf("client error %#v lacks the stopped-at-Work-PC reason", client.Err())
	}
	if got := client.Err().Error(); got != "the person at the Work PC stopped sharing the screen" {
		t.Fatalf("error text %q", got)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("ServeLive after Stop sharing: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("ServeLive did not return after Stop sharing")
	}
	if EndedByWorkPC(errors.New("screen session closed")) {
		t.Fatal("a plain close counts as ended by the Work PC")
	}
}
