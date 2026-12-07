//go:build windows

package homewindows

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"strconv"
	"testing"
	"time"

	"deskferry/internal/screenview"
	"deskferry/internal/tunnel"
)

// TestManualScreenMicReachesWorkPC takes control of a saved destination,
// turns on its remote microphone and sends a 440 Hz tone for
// DESKFERRY_MANUAL_MIC_SECONDS (default 20), the way the viewer sends the
// user's microphone. Record the Work PC's "CABLE Output" meanwhile to check
// it arrives. Set DESKFERRY_MANUAL_MIC_DESTINATION to a destination name.
func TestManualScreenMicReachesWorkPC(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_MIC_DESTINATION")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_MIC_DESTINATION to speak through a destination")
	}
	seconds := 20
	if value, err := strconv.Atoi(os.Getenv("DESKFERRY_MANUAL_MIC_SECONDS")); err == nil && value > 0 {
		seconds = value
	}
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := selectDestinationConfig(&cfg, name); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds+60)*time.Second)
	defer cancel()
	conn, route, err := dialRelayService(ctx, cfg, tunnel.ServiceScreen)
	if err != nil {
		t.Fatal(err)
	}
	client, err := screenview.StartLive(ctx, conn, screenview.LiveClientOptions{
		ScreenKey: cfg.screenKey(), Client: "agent", Name: "DeskFerry microphone check",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	t.Logf("relay=%s mic capability=%v", route.RelayAddr, client.HasCapability(screenview.CapabilityMic))
	if err := client.SetMic(ctx, true); err == nil {
		t.Fatal("the Work PC accepted the microphone without control")
	} else {
		t.Logf("without control the microphone is refused: %v", err)
	}
	if err := client.SetControl(ctx, true, false); err != nil {
		t.Fatalf("take control: %v", err)
	}
	defer client.SetControl(context.Background(), false, false)
	if err := client.SetMic(ctx, true); err != nil {
		t.Fatalf("turn on the microphone: %v", err)
	}
	t.Logf("microphone on at %s", time.Now().Format("15:04:05"))
	const chunk = screenview.MicRate / 50 // 20 ms
	pcm := make([]byte, chunk*2)
	sent := 0
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for end := time.Now().Add(time.Duration(seconds) * time.Second); time.Now().Before(end); {
		<-ticker.C
		for i := range chunk {
			value := 12000 * math.Sin(2*math.Pi*440*float64(sent+i)/screenview.MicRate)
			binary.LittleEndian.PutUint16(pcm[i*2:], uint16(int16(value)))
		}
		sent += chunk
		if err := client.SendMic(pcm); err != nil {
			t.Fatalf("send microphone audio: %v", err)
		}
	}
	raw, _ := client.Call(ctx, screenview.Command{Cmd: "status"})
	t.Logf("sent %.1fs of tone; work status: %s", float64(sent)/screenview.MicRate, raw)
	if err := client.SetMic(ctx, false); err != nil {
		t.Errorf("turn off the microphone: %v", err)
	}
}
