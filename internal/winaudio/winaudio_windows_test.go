//go:build windows

package winaudio

import (
	"context"
	"testing"
	"time"
)

func TestDevicesCaptureAndPlayback(t *testing.T) {
	outputs, err := Devices(false)
	if err != nil {
		t.Skipf("no audio system: %v", err)
	}
	inputs, _ := Devices(true)
	t.Logf("outputs %q; inputs %q", outputs, inputs)
	if len(outputs) == 0 {
		t.Skip("no audio output on this PC")
	}
	format := Format{Rate: 48000, Channels: 2}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	chunks := 0
	if err := NewLoopback(format).Run(ctx, func(pcm []byte) { chunks++ }); err != nil {
		t.Fatalf("loopback capture: %v", err)
	}
	t.Logf("loopback delivered %d chunks (none while nothing plays)", chunks)
	player, err := NewPlayer(format, PlayerOptions{})
	if err != nil {
		t.Fatalf("open the default output: %v", err)
	}
	defer player.Close()
	player.Write(make([]byte, format.Rate/10*format.FrameBytes())) // 100 ms of silence
	time.Sleep(300 * time.Millisecond)
	t.Logf("played silence to %q", player.Name())
}

func TestLoopbackHearsPlayback(t *testing.T) {
	if outputs, err := Devices(false); err != nil || len(outputs) == 0 {
		t.Skip("no audio output on this PC")
	}
	format := Format{Rate: 48000, Channels: 2}
	player, err := NewPlayer(format, PlayerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer player.Close()
	// A 440 Hz tone at about -50 dBFS: practically inaudible, but not silence.
	tone := make([]byte, format.Rate*format.FrameBytes())
	for i := 0; i < format.Rate; i++ {
		value := int16(100 * sinApprox(float64(i)*440/float64(format.Rate)))
		for channel := 0; channel < 2; channel++ {
			tone[(i*2+channel)*2] = byte(value)
			tone[(i*2+channel)*2+1] = byte(uint16(value) >> 8)
		}
	}
	player.Write(tone)
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	peak := 0
	_ = NewLoopback(format).Run(ctx, func(pcm []byte) {
		for i := 0; i+1 < len(pcm); i += 2 {
			if v := int(int16(uint16(pcm[i]) | uint16(pcm[i+1])<<8)); v > peak {
				peak = v
			}
		}
	})
	t.Logf("loopback peak %d while playing a tone of peak 100", peak)
	if peak < 30 {
		t.Fatal("loopback did not capture the tone")
	}
}

// sinApprox is sin(2*pi*x) without importing math into the test's hot loop.
func sinApprox(x float64) float64 {
	x -= float64(int(x))
	if x > 0.5 {
		return -sinApprox(x - 0.5)
	}
	return 16 * x * (0.5 - x) / (1.25 - 4*x*(0.5-x))
}
