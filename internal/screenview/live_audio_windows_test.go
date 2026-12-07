//go:build windows

package screenview

import (
	"bytes"
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"deskferry/internal/mfcodec"
	"deskferry/internal/winaudio"
)

// TestLiveAudioEndToEnd plays a near-silent tone on this PC, streams it as
// the Work PC's sound through a live session, and decodes it on the client
// side, as the Windows viewer does.
func TestLiveAudioEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("plays audio for a few seconds")
	}
	if outputs, err := winaudio.Devices(false); err != nil || len(outputs) == 0 {
		t.Skip("no audio output on this PC")
	}
	format := winaudio.Format{Rate: 48000, Channels: 2}
	player, err := winaudio.NewPlayer(format, winaudio.PlayerOptions{Limit: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer player.Close()
	tone := make([]byte, 2*format.Rate*format.FrameBytes())
	for i := 0; i < 2*format.Rate; i++ {
		value := int16(200 * tonesample(float64(i)*440/float64(format.Rate)))
		for c := 0; c < 2; c++ {
			tone[(i*2+c)*2], tone[(i*2+c)*2+1] = byte(value), byte(uint16(value)>>8)
		}
	}
	serverSide, clientSide := net.Pipe()
	key := DeriveScreenKey("room", "secret")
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
			ScreenKey: key, Source: newFakeSource(200, 130), Host: &fakeHost{}, Logf: t.Logf, Audio: WindowsAudioSource})
		_ = serverSide.Close()
	}()
	decoder, err := mfcodec.NewAACDecoder(48000, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	var mu sync.Mutex
	peak, decoded := 0, 0
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := StartLive(ctx, clientSide, LiveClientOptions{ScreenKey: key, Client: "viewer", Name: "test", OnAudio: func(adts []byte) {
		pcm, err := decoder.Decode(adts)
		if err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		decoded += len(pcm)
		for i := 0; i+1 < len(pcm); i += 2 {
			if v := int(int16(uint16(pcm[i]) | uint16(pcm[i+1])<<8)); v > peak {
				peak = v
			}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	time.Sleep(300 * time.Millisecond)
	player.Write(tone)
	time.Sleep(2500 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	t.Logf("decoded %d bytes (%.2f s) of the Work PC's sound, peak %d (tone peak 200)", decoded, float64(decoded)/float64(format.Rate*format.FrameBytes()), peak)
	if decoded < format.Rate*format.FrameBytes() || peak < 100 {
		t.Fatal("the played tone did not arrive through the session")
	}
}

func tonesample(x float64) float64 {
	x -= float64(int(x))
	if x > 0.5 {
		return -tonesample(x - 0.5)
	}
	return 16 * x * (0.5 - x) / (1.25 - 4*x*(0.5-x))
}
