//go:build windows

package screenview

import "testing"

// TestEnumerateDisplaysManyTimes lists the monitors more often than Go allows
// callbacks per process (about 2000): one callback per listing crashed the
// capture helper after about an hour of sharing.
func TestEnumerateDisplaysManyTimes(t *testing.T) {
	first := enumerateDisplays()
	for i := 0; i < 5000; i++ {
		if got := enumerateDisplays(); len(got) != len(first) {
			t.Fatalf("listing %d found %d monitors, the first found %d", i, len(got), len(first))
		}
	}
	if len(first) == 0 {
		t.Log("no monitors are visible to this test (no interactive desktop)")
	}
}
