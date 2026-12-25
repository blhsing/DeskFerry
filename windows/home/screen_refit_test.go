//go:build windows

package homewindows

import (
	"image"
	"reflect"
	"testing"

	"deskferry/internal/screenview"
)

func TestPlaceFullscreen(t *testing.T) {
	laptop := screenview.Display{ID: `\\.\DISPLAY1`, Width: 2880, Height: 1800, Primary: true}
	tv := screenview.Display{ID: `\\.\DISPLAY2`, X: 1, Y: -2160, Width: 3840, Height: 2160}
	renamed := tv
	renamed.ID = `\\.\DISPLAY19`
	resized := tv
	resized.Width, resized.Height = 1920, 1080
	single := []fullscreenPlace{{tv, "R1"}}
	both := []fullscreenPlace{{laptop, "R1"}, {tv, "R2"}}
	for _, test := range []struct {
		name   string
		locals []screenview.Display
		wanted []fullscreenPlace
		want   []string
	}{
		{"nothing changed", []screenview.Display{laptop, tv}, single, []string{"", "R1"}},
		{"its monitor is gone", []screenview.Display{laptop}, single, []string{"R1"}},
		{"its monitor is back", []screenview.Display{laptop, tv}, single, []string{"", "R1"}},
		{"back under another number", []screenview.Display{laptop, renamed}, single, []string{"", "R1"}},
		{"another resolution", []screenview.Display{laptop, resized}, single, []string{"", "R1"}},
		{"one of two is gone", []screenview.Display{laptop}, both, []string{"R1"}},
		{"the other of two is gone", []screenview.Display{tv}, both, []string{"R2"}},
		{"no monitor", nil, both, []string{}},
	} {
		got := []string{}
		for _, assignment := range placeFullscreen(test.locals, test.wanted) {
			got = append(got, assignment.Remote)
		}
		if !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: %q, want %q", test.name, got, test.want)
		}
	}
}

func TestKeepOnScreen(t *testing.T) {
	laptop, tv := image.Rect(0, 0, 2880, 1800), image.Rect(1, -2160, 3841, 0)
	bar := func(x, y int) image.Rectangle { return image.Rect(x, y, x+500, y+40) }
	for _, test := range []struct {
		name     string
		window   image.Rectangle
		monitors []image.Rectangle
		want     image.Rectangle
	}{
		{"already on it", bar(1190, 12), []image.Rectangle{laptop}, bar(1190, 12)},
		{"left where the monitor was", bar(1670, -2148), []image.Rectangle{laptop}, bar(1670, 0)},
		{"on the other monitor", bar(1670, -2148), []image.Rectangle{laptop, tv}, bar(1670, -2148)},
		{"dragged off the right edge", bar(2870, 900), []image.Rectangle{laptop}, bar(2380, 900)},
		{"no monitor", bar(9, 9), nil, bar(9, 9)},
	} {
		if got := keepOnScreen(test.window, test.monitors); got != test.want {
			t.Errorf("%s: %v, want %v", test.name, got, test.want)
		}
	}
}
