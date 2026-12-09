//go:build windows

package homewindows

import (
	"context"
	"image"
	"os"
	"runtime"
	"testing"
	"time"

	"deskferry/internal/screenview"
)

// TestManualPrivacyScreen turns a destination's privacy screen on and off
// and checks that the session still gets the picture, that the Work PC
// records its muted speaker (the record file, read through
// DESKFERRY_MANUAL_PRIVACY_RECORD) and that ending the session unmutes it.
// Set DESKFERRY_MANUAL_PRIVACY_DESTINATION.
func TestManualPrivacyScreen(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_PRIVACY_DESTINATION")
	record := os.Getenv("DESKFERRY_MANUAL_PRIVACY_RECORD")
	if name == "" || record == "" {
		t.Skip("set DESKFERRY_MANUAL_PRIVACY_DESTINATION and DESKFERRY_MANUAL_PRIVACY_RECORD")
	}
	runtime.LockOSThread()
	activateAppManifest(t)
	cfg, err := loadConfig("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := selectDestinationConfig(&cfg, name); err != nil {
		t.Fatal(err)
	}
	viewer := &screenViewer{owner: &clientApp{cfg: cfg}, cfg: cfg, inputs: make(chan screenview.InputEvent, 2048)}
	if err := viewer.createWindow("DeskFerry privacy test"); err != nil {
		t.Fatal(err)
	}
	viewer.mw.Show()
	viewer.start()
	recordExists := func() (bool, string) {
		data, err := os.ReadFile(record)
		return err == nil, string(data)
	}
	brightness := func(client *screenview.LiveClient) float64 {
		var sum, count float64
		client.WithFramebuffer(func(fb *image.RGBA, _ uint64, _ bool) {
			if fb == nil {
				return
			}
			for i := 0; i < len(fb.Pix); i += 4 * 101 {
				sum += float64(fb.Pix[i]) + float64(fb.Pix[i+1]) + float64(fb.Pix[i+2])
				count += 3
			}
		})
		if count == 0 {
			return -1
		}
		return sum / count
	}
	call := func(client *screenview.LiveClient, on bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		got, err := client.SetPrivacy(ctx, on)
		t.Logf("privacy %v: got %v, err %v", on, got, err)
		if err != nil || got != on {
			t.Errorf("privacy %v failed: %v", on, err)
		}
	}
	go func() {
		defer viewer.mw.Synchronize(func() { viewer.mw.Close() })
		time.Sleep(8 * time.Second)
		client := viewer.liveClient()
		if client == nil || !client.HasCapability(screenview.CapabilityPrivacy) {
			t.Error("no live session with the privacy capability")
			return
		}
		before := brightness(client)
		call(client, true)
		time.Sleep(4 * time.Second)
		exists, data := recordExists()
		t.Logf("with privacy: picture brightness %.1f (before %.1f), status privacy %v, record %v %s", brightness(client), before, client.Status().Privacy, exists, data)
		if !exists {
			t.Error("the Work PC kept no mute record")
		}
		if brightness(client) < before/3 {
			t.Error("the session's picture went dark")
		}
		call(client, false)
		time.Sleep(2 * time.Second)
		if exists, data := recordExists(); exists {
			t.Errorf("the mute record stayed after privacy was turned off: %s", data)
		}
		call(client, true)
		time.Sleep(3 * time.Second)
		t.Log("closing the viewer with the privacy screen on")
	}()
	viewer.mw.Run()
	time.Sleep(6 * time.Second)
	if exists, data := recordExists(); exists {
		t.Errorf("ending the session left the speakers muted: %s", data)
	} else {
		t.Log("ending the session unmuted the speakers")
	}
}
