package screenview

import (
	"bytes"
	"context"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// arrangingHost is a Work PC that records gathering and resolution changes.
type arrangingHost struct {
	fakeHost
	mu       sync.Mutex
	gathered string
	targets  []DisplayTarget
	restored int
}

func (h *arrangingHost) GatherWindows(display string) (GatherResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gathered = display
	return GatherResult{Display: display, Moved: 3, Failed: 1}, nil
}

func (h *arrangingHost) MatchDisplays(targets []DisplayTarget) ([]DisplayMatch, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.targets = targets
	return []DisplayMatch{{Display: targets[0].Display, Width: targets[0].Width, Height: targets[0].Height, Match: MatchExact}}, nil
}

func (h *arrangingHost) RestoreDisplays() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.targets = nil
	h.restored++
	return nil
}

func (h *arrangingHost) matched() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.targets != nil
}

func startArrangingPair(t *testing.T, controlAllowed bool) (*LiveClient, *arrangingHost, chan error) {
	t.Helper()
	key := DeriveScreenKey("room", "secret")
	serverSide, clientSide := net.Pipe()
	host := &arrangingHost{}
	served := make(chan error, 1)
	go func() {
		defer serverSide.Close()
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
		served <- ServeLive(context.Background(), serverSide, request, LiveServerOptions{ScreenKey: key, ControlAllowed: controlAllowed, Source: newFakeSource(200, 130), Host: host, Version: "test", Logf: t.Logf})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := StartLive(ctx, clientSide, LiveClientOptions{ScreenKey: key, Client: "viewer", Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client, host, served
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never happened: %s", what)
}

func TestGatherAndMatchNeedControl(t *testing.T) {
	client, host, _ := startArrangingPair(t, true)
	if !client.HasCapability(CapabilityGatherWindows) || !client.HasCapability(CapabilityMatchDisplays) {
		t.Fatalf("capabilities %v", client.Hello().Capabilities)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	targets := []DisplayTarget{{Display: `\\.\DISPLAY1`, Width: 1920, Height: 1080}}
	if _, err := client.GatherWindows(ctx, `\\.\DISPLAY1`); err == nil || !strings.Contains(err.Error(), "control_not_enabled") {
		t.Fatalf("gathering without control: %v", err)
	}
	if _, err := client.MatchDisplays(ctx, targets); err == nil || !strings.Contains(err.Error(), "control_not_enabled") {
		t.Fatalf("matching without control: %v", err)
	}
	if err := client.SetControl(ctx, true, false); err != nil {
		t.Fatal(err)
	}
	result, err := client.GatherWindows(ctx, `\\.\DISPLAY2`)
	if err != nil || result != (GatherResult{Display: `\\.\DISPLAY2`, Moved: 3, Failed: 1}) || host.gathered != `\\.\DISPLAY2` {
		t.Fatalf("gathered %+v on %q: %v", result, host.gathered, err)
	}
	matches, err := client.MatchDisplays(ctx, targets)
	if err != nil || len(matches) != 1 || matches[0].Match != MatchExact || !reflect.DeepEqual(host.targets, targets) {
		t.Fatalf("matched %+v (host %+v): %v", matches, host.targets, err)
	}
	// Asking for nothing restores, as leaving full screen does.
	if _, err := client.MatchDisplays(ctx, nil); err != nil || host.matched() {
		t.Fatalf("still matched after asking for none: %v", err)
	}
}

func TestMatchedResolutionEndsWithControlAndSession(t *testing.T) {
	client, host, served := startArrangingPair(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	match := func() {
		t.Helper()
		if err := client.SetControl(ctx, true, false); err != nil {
			t.Fatal(err)
		}
		if _, err := client.MatchDisplays(ctx, []DisplayTarget{{Display: "1", Width: 1920, Height: 1080}}); err != nil || !host.matched() {
			t.Fatalf("not matched: %v", err)
		}
	}
	match()
	if err := client.SetControl(ctx, false, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, "resolution restored with control released", func() bool { return !host.matched() })
	match()
	_ = client.Close()
	select {
	case <-served:
	case <-time.After(3 * time.Second):
		t.Fatal("the session did not end")
	}
	if host.matched() {
		t.Fatal("the resolution outlived its session")
	}
}

func TestGatherAndMatchHiddenWhenControlIsNotAllowed(t *testing.T) {
	client, _, _ := startArrangingPair(t, false)
	if client.HasCapability(CapabilityGatherWindows) || client.HasCapability(CapabilityMatchDisplays) {
		t.Fatalf("capabilities %v", client.Hello().Capabilities)
	}
}
