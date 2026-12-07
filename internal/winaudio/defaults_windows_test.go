//go:build windows

package winaudio

import (
	"testing"

	"golang.org/x/sys/windows"
)

// remoteSession reports whether this is a Remote Desktop session, whose
// "Remote Audio" endpoint Windows will not accept as a default.
func remoteSession() bool {
	const smRemoteSession = 0x1000
	value, _, _ := windows.NewLazySystemDLL("user32.dll").NewProc("GetSystemMetrics").Call(smRemoteSession)
	return value != 0
}

// TestDefaultEndpointsRoundTrip reads the default devices and sets them again
// unchanged, which exercises the policy interface without changing anything.
func TestDefaultEndpointsRoundTrip(t *testing.T) {
	output, microphone, err := DefaultEndpoints()
	if err != nil || output == "" {
		t.Skipf("no default output: %v", err)
	}
	t.Logf("default output %s, microphone %s", output, microphone)
	if err := SetDefaultEndpoint(output); err != nil {
		if remoteSession() {
			t.Skipf("Remote Desktop's audio device cannot be made the default: %v", err)
		}
		t.Fatal(err)
	}
	after, _, _ := DefaultEndpoints()
	if after != output {
		t.Fatalf("the default output changed from %s to %s", output, after)
	}
}
