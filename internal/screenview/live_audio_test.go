package screenview

import (
	"bytes"
	"context"
	"net"
	"sync"
	"testing"
	"time"
)

type fakeAudioSource struct{}

func (fakeAudioSource) Run(ctx context.Context, deliver func(adts []byte)) error {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			deliver([]byte{0xFF, 0xF1, 1, 2, 3})
		}
	}
}

type fakeMic struct {
	mu     sync.Mutex
	pcm    []byte
	closed bool
}

func (m *fakeMic) Write(pcm []byte) {
	m.mu.Lock()
	m.pcm = append(m.pcm, pcm...)
	m.mu.Unlock()
}

func (m *fakeMic) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
}

func (m *fakeMic) state() (int, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pcm), m.closed
}

func TestLiveAudioAndMicrophone(t *testing.T) {
	serverSide, clientSide := net.Pipe()
	key := DeriveScreenKey("room", "secret")
	mic := &fakeMic{}
	var stateMu sync.Mutex
	var states []SessionState
	go func() {
		line, err := readLine(serverSide, 1<<20)
		if err != nil {
			return
		}
		request, err := ReadRequest(bytes.NewReader(line))
		if err != nil {
			return
		}
		_ = ServeLive(context.Background(), serverSide, request, LiveServerOptions{
			ScreenKey: key, ControlAllowed: true, Source: newFakeSource(200, 130), Host: &fakeHost{}, Logf: t.Logf,
			Audio: func() (AudioSource, error) { return fakeAudioSource{}, nil },
			Mic:   func() (MicSink, error) { return mic, nil },
			OnState: func(state SessionState) {
				stateMu.Lock()
				states = append(states, state)
				stateMu.Unlock()
			},
		})
		_ = serverSide.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var audioMu sync.Mutex
	audioRecords := 0
	client, err := StartLive(ctx, clientSide, LiveClientOptions{ScreenKey: key, Client: "viewer", Name: "test",
		OnAudio: func(adts []byte) {
			audioMu.Lock()
			audioRecords++
			audioMu.Unlock()
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if !client.HasCapability(CapabilityAudio) || !client.HasCapability(CapabilityMic) {
		t.Fatalf("capabilities %v lack audio or mic", client.Hello().Capabilities)
	}
	time.Sleep(300 * time.Millisecond)
	audioMu.Lock()
	received := audioRecords
	audioMu.Unlock()
	if received == 0 {
		t.Fatal("no audio arrived")
	}
	if err := client.SetAudio(ctx, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	audioMu.Lock()
	afterMute := audioRecords
	audioMu.Unlock()
	time.Sleep(200 * time.Millisecond)
	audioMu.Lock()
	if audioRecords != afterMute {
		t.Fatal("audio kept arriving after it was turned off")
	}
	audioMu.Unlock()

	if err := client.SetMic(ctx, true); err == nil {
		t.Fatal("the microphone was accepted without control")
	}
	if err := client.SetControl(ctx, true, false); err != nil {
		t.Fatal(err)
	}
	if err := client.SetMic(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := client.SendMic(make([]byte, 640)); err != nil {
		t.Fatal(err)
	}
	// A round trip makes sure the mic record was handled before checking.
	if _, err := client.Call(ctx, Command{Cmd: "status"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := mic.state(); got != 640 {
		t.Fatalf("the microphone received %d bytes; want 640", got)
	}
	stateMu.Lock()
	micShown := false
	for _, state := range states {
		micShown = micShown || state.MicActive
	}
	stateMu.Unlock()
	if !micShown {
		t.Fatal("the banner was not told the microphone is in use")
	}
	if err := client.SetControl(ctx, false, false); err != nil {
		t.Fatal(err)
	}
	if _, closed := mic.state(); !closed {
		t.Fatal("the microphone stayed open after control ended")
	}
	_ = client.SendMic(make([]byte, 640))
	if _, err := client.Call(ctx, Command{Cmd: "status"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := mic.state(); got != 640 {
		t.Fatalf("microphone audio was accepted without control (%d bytes)", got)
	}
}
