//go:build windows

package winaudio

import "testing"

// TestDefaultEndpointsRoundTrip reads the default devices and sets them again
// unchanged, which exercises the policy interface without changing anything.
func TestDefaultEndpointsRoundTrip(t *testing.T) {
	output, microphone, err := DefaultEndpoints()
	if err != nil || output == "" {
		t.Skipf("no default output: %v", err)
	}
	t.Logf("default output %s, microphone %s", output, microphone)
	if err := SetDefaultEndpoint(output); err != nil {
		t.Fatal(err)
	}
	after, _, _ := DefaultEndpoints()
	if after != output {
		t.Fatalf("the default output changed from %s to %s", output, after)
	}
}
