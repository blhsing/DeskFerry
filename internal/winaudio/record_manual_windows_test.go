//go:build windows

package winaudio

import (
	"context"
	"encoding/binary"
	"os"
	"strconv"
	"testing"
	"time"
)

// TestManualRecordNamedMicrophone records from the microphone whose name
// contains DESKFERRY_MANUAL_RECORD_DEVICE (for example "CABLE Output") for
// DESKFERRY_MANUAL_RECORD_SECONDS (default 30) and reports each second's
// loudest sample, to check what reaches a Work PC's remote microphone.
func TestManualRecordNamedMicrophone(t *testing.T) {
	name := os.Getenv("DESKFERRY_MANUAL_RECORD_DEVICE")
	if name == "" {
		t.Skip("set DESKFERRY_MANUAL_RECORD_DEVICE to record a microphone")
	}
	seconds := 30
	if value, err := strconv.Atoi(os.Getenv("DESKFERRY_MANUAL_RECORD_SECONDS")); err == nil && value > 0 {
		seconds = value
	}
	format := Format{Rate: 16000, Channels: 1}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	defer cancel()
	var bytes, peak int
	second := time.Now().Add(time.Second)
	capture := &Capture{format: format, device: name}
	err := capture.Run(ctx, func(pcm []byte) {
		bytes += len(pcm)
		for i := 0; i+1 < len(pcm); i += 2 {
			sample := int(int16(binary.LittleEndian.Uint16(pcm[i:])))
			if sample < 0 {
				sample = -sample
			}
			peak = max(peak, sample)
		}
		if time.Now().After(second) {
			t.Logf("%s: %.2fs recorded, peak %d", time.Now().Format("15:04:05"), float64(bytes)/float64(format.Rate*2), peak)
			bytes, peak = 0, 0
			second = second.Add(time.Second)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}
