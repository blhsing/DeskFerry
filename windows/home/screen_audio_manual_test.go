//go:build windows

package homewindows

import (
	"context"
	"encoding/binary"
	"os"
	"sync"
	"testing"
	"time"

	"deskferry/internal/mfcodec"
	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
)

// TestManualScreenAudioArrives listens to a saved destination's sound,
// read-only, for DESKFERRY_MANUAL_AUDIO_SECONDS (default 40) and reports every
// 5 seconds how much audio arrived and its loudest sample. Set
// DESKFERRY_MANUAL_AUDIO_DESTINATION to a destination name and play something
// on that PC; a silent PC sends nothing.
func TestManualScreenAudioArrives(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_AUDIO_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_AUDIO_DESTINATION to listen to a destination")
	}
	seconds := 40
	if value := os.Getenv("DESKFERRY_MANUAL_AUDIO_SECONDS"); value != "" {
		if parsed, err := time.ParseDuration(value + "s"); err == nil {
			seconds = int(parsed.Seconds())
		}
	}
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := selectDestinationConfig(&cfg, name); err != nil {
		t.Fatal(err)
	}
	decoder, err := mfcodec.NewAACDecoder(48000, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds+60)*time.Second)
	defer cancel()
	conn, route, err := dialRelayService(ctx, cfg, tunnel.ServiceScreen)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var frames, compressed, pcmBytes, decodeErrors int
	var peak int16
	client, err := screenview.StartLive(ctx, conn, screenview.LiveClientOptions{
		ScreenKey: cfg.screenKey(), Client: "agent", Name: "DeskFerry sound check",
		OnAudio: func(adts []byte) {
			pcm, err := decoder.Decode(adts)
			mu.Lock()
			defer mu.Unlock()
			frames++
			compressed += len(adts)
			if err != nil {
				decodeErrors++
				return
			}
			pcmBytes += len(pcm)
			for i := 0; i+1 < len(pcm); i += 2 {
				sample := int16(binary.LittleEndian.Uint16(pcm[i:]))
				if sample < 0 {
					sample = -sample
				}
				if sample > peak {
					peak = sample
				}
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	t.Logf("relay=%s audio capability=%v", route.RelayAddr, client.HasCapability(screenview.CapabilityAudio))
	for elapsed := 0; elapsed < seconds; elapsed += 5 {
		time.Sleep(5 * time.Second)
		mu.Lock()
		t.Logf("after %ds: frames=%d kbit/s=%.0f decoded=%.2fs peak=%d decode_errors=%d", elapsed+5, frames,
			float64(compressed*8)/1000/5, float64(pcmBytes)/(48000*2*2), peak, decodeErrors)
		frames, compressed, pcmBytes, decodeErrors, peak = 0, 0, 0, 0, 0
		mu.Unlock()
	}
}
