package screenview

import (
	"image"
	"testing"
)

func TestChooseDisplayMode(t *testing.T) {
	own := displayMode{2880, 1800, 120, 32}
	modes := []displayMode{
		{640, 480, 60, 32}, {1280, 720, 60, 32}, {1600, 900, 60, 32}, {1920, 1080, 60, 32}, {1920, 1080, 120, 32}, {1920, 1080, 144, 32},
		{1920, 1200, 120, 32}, {2880, 1800, 60, 32}, {2880, 1800, 120, 32}, {320, 180, 60, 32},
	}
	for _, test := range []struct {
		name          string
		width, height int
		want          displayMode
		match         string
	}{
		{"exact, at its own refresh rate", 1920, 1080, displayMode{1920, 1080, 120, 32}, MatchExact},
		{"its own mode", 2880, 1800, displayMode{2880, 1800, 120, 32}, MatchExact},
		{"largest of the same shape that fits", 2560, 1440, displayMode{1920, 1080, 120, 32}, MatchSameShape},
		{"nothing of that shape", 1080, 1920, own, MatchNone},
		{"only tiny modes of that shape", 1024, 576, own, MatchNone},
	} {
		if got, match := chooseDisplayMode(modes, own, test.width, test.height); got != test.want || match != test.match {
			t.Errorf("%s: %dx%d gave %+v %s, want %+v %s", test.name, test.width, test.height, got, match, test.want, test.match)
		}
	}
	// 1366x768 counts as 16:9.
	if got, match := chooseDisplayMode([]displayMode{{1366, 768, 60, 32}}, own, 1920, 1080); match != MatchSameShape || got.Width != 1366 {
		t.Errorf("1366x768 for 1920x1080 gave %+v %s", got, match)
	}
}

func TestFitWindowRect(t *testing.T) {
	from, to := image.Rect(0, -2160, 3840, -40), image.Rect(0, 0, 1920, 1040)
	for _, test := range []struct {
		name      string
		window    image.Rectangle
		resizable bool
		want      image.Rectangle
	}{
		{"fits: keeps its size at the left top", image.Rect(0, -2160, 800, -1560), true, image.Rect(0, 0, 800, 600)},
		{"fits: stays at the right bottom", image.Rect(3040, -640, 3840, -40), true, image.Rect(1120, 440, 1920, 1040)},
		{"too large: shrinks to the work area", image.Rect(100, -2000, 3700, -100), true, image.Rect(0, 0, 1920, 1040)},
		{"too large and fixed: top left stays visible", image.Rect(100, -2000, 2700, -500), false, image.Rect(0, 0, 2600, 1500)},
		{"partly off its monitor: comes fully in", image.Rect(-300, -2300, 500, -1700), true, image.Rect(0, 0, 800, 600)},
	} {
		if got := fitWindowRect(test.window, from, to, test.resizable); got != test.want {
			t.Errorf("%s: %v, want %v", test.name, got, test.want)
		}
	}
}
