//go:build windows

package uikit

import "testing"

func TestCentreOffset(t *testing.T) {
	for _, test := range []struct{ given, real, want int32 }{
		{28, 25, 1},
		{32, 25, 3},
		{56, 50, 3},
		{25, 25, 0},
		{20, 25, 0},
		{28, 0, 0},
	} {
		if got := centreOffset(test.given, test.real); got != test.want {
			t.Errorf("centreOffset(%d, %d) = %d, want %d", test.given, test.real, got, test.want)
		}
	}
}
