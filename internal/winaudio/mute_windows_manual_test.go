//go:build windows

package winaudio

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"sync"
	"testing"
	"time"
)

// TestManualLoopbackWhileMuted plays a quiet tone and measures what loopback
// capture of the default output receives while it plays normally, muted, and
// at zero volume. Set DESKFERRY_MANUAL_MUTE=1; mute and volume are restored.
func TestManualLoopbackWhileMuted(t *testing.T) {
	if os.Getenv("DESKFERRY_MANUAL_MUTE") == "" {
		t.Skip("set DESKFERRY_MANUAL_MUTE=1 to play a quiet tone on this PC")
	}
	format := Format{Rate: 48000, Channels: 2}
	wasMuted, err := OutputMuted()
	if err != nil {
		t.Fatal(err)
	}
	wasVolume, err := OutputVolume()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("before: muted=%v volume=%.2f", wasMuted, wasVolume)
	defer func() {
		_ = SetOutputMuted(wasMuted)
		_ = SetOutputVolume(wasVolume)
		muted, _ := OutputMuted()
		volume, _ := OutputVolume()
		t.Logf("restored: muted=%v volume=%.2f", muted, volume)
	}()
	player, err := NewPlayer(format, PlayerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer player.Close()
	var mu sync.Mutex
	var sum float64
	var count int
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = NewLoopback(format).Run(ctx, func(pcm []byte) {
			mu.Lock()
			for i := 0; i+1 < len(pcm); i += 2 {
				v := float64(int16(binary.LittleEndian.Uint16(pcm[i:])))
				sum += v * v
				count++
			}
			mu.Unlock()
		})
	}()
	stop := make(chan struct{})
	go func() {
		// A 440 Hz tone at 5% of full scale, in 20 ms blocks.
		phase := 0.0
		block := make([]byte, 960*4)
		for {
			select {
			case <-stop:
				return
			default:
			}
			for i := 0; i < 960; i++ {
				v := int16(0.05 * 32767 * math.Sin(phase))
				phase += 2 * math.Pi * 440 / 48000
				binary.LittleEndian.PutUint16(block[i*4:], uint16(v))
				binary.LittleEndian.PutUint16(block[i*4+2:], uint16(v))
			}
			player.Write(block)
			time.Sleep(20 * time.Millisecond)
		}
	}()
	defer close(stop)
	measure := func(name string) float64 {
		time.Sleep(300 * time.Millisecond)
		mu.Lock()
		sum, count = 0, 0
		mu.Unlock()
		time.Sleep(1200 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		rms := 0.0
		if count > 0 {
			rms = math.Sqrt(sum / float64(count))
		}
		t.Logf("%s: loopback RMS %.1f over %d samples", name, rms, count)
		return rms
	}
	_ = SetOutputMuted(false)
	normal := measure("playing")
	_ = SetOutputMuted(true)
	muted := measure("muted")
	_ = SetOutputMuted(false)
	_ = SetOutputVolume(0)
	zero := measure("volume 0")
	t.Logf("muted keeps %.0f%% of the sound in loopback; volume 0 keeps %.0f%%", 100*muted/math.Max(normal, 1), 100*zero/math.Max(normal, 1))
}
