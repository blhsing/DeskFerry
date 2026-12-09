//go:build windows

package sharebanner

import (
	"testing"

	"github.com/lxn/win"
)

// place returns where the banner at index sits among row (all others not
// self), in a 1920-wide work area with banners 8 px from the top and apart.
func place(row []rowBanner, index int, moved ...win.RECT) (int32, int32) {
	banners := append([]rowBanner(nil), row...)
	banners[index].self = true
	return rowPlace(win.RECT{Right: 1920, Bottom: 1040}, 8, 8, banners, moved)
}

func TestRowPlaceSpreadsBannersFromTheCentre(t *testing.T) {
	one := []rowBanner{{width: 400, height: 60}}
	if x, y := place(one, 0); x != 960 || y != 8 {
		t.Fatalf("a single banner sits at %d,%d; want the top centre 960,8", x, y)
	}
	// Two banners side by side, 8 apart, centred: 556..956 and 964..1364.
	two := []rowBanner{{width: 400, height: 60}, {width: 400, height: 60}}
	x0, y0 := place(two, 0)
	x1, y1 := place(two, 1)
	if y0 != 8 || y1 != 8 {
		t.Fatalf("two banners at heights %d and %d; want both at the top (8)", y0, y1)
	}
	if x0 != 756 || x1 != 1164 {
		t.Fatalf("two banners centred at %d and %d; want 756 and 1164", x0, x1)
	}
	if (x0+x1)/2 != 960 {
		t.Fatalf("the pair is centred at %d; want the screen centre", (x0+x1)/2)
	}
	// A third banner re-centres all three.
	three := append(two, rowBanner{width: 400, height: 60})
	xs := []int32{}
	for index := range three {
		x, y := place(three, index)
		if y != 8 {
			t.Fatalf("banner %d at height %d; want 8", index, y)
		}
		xs = append(xs, x)
	}
	if xs[1] != 960 || xs[0] != 552 || xs[2] != 1368 {
		t.Fatalf("three banners centred at %v; want 552, 960, 1368", xs)
	}
	// A minimized banner is narrower; the row still centres.
	mixed := []rowBanner{{width: 400, height: 60}, {width: 150, height: 40}}
	a, _ := place(mixed, 0)
	b, _ := place(mixed, 1)
	left, right := a-200, b+75
	if b-75-(a+200) != 8 || (left+right)/2 != 960 {
		t.Fatalf("a full and a minimized banner span %d..%d; want 8 apart, centred at 960", left, right)
	}
}

func TestRowPlaceWrapsAndKeepsClearOfDraggedBanners(t *testing.T) {
	// Five 400-wide banners do not fit 1920: four on the first row, one below.
	five := make([]rowBanner, 5)
	for index := range five {
		five[index] = rowBanner{width: 400, height: 60}
	}
	if _, y := place(five, 3); y != 8 {
		t.Fatalf("the fourth banner is at height %d; want the first row (8)", y)
	}
	if x, y := place(five, 4); x != 960 || y != 76 {
		t.Fatalf("the fifth banner is at %d,%d; want centred on the second row (960,76)", x, y)
	}
	// A banner dragged to the top centre pushes the row below it.
	dragged := win.RECT{Left: 860, Top: 8, Right: 1260, Bottom: 68}
	if x, y := place([]rowBanner{{width: 400, height: 60}}, 0, dragged); x != 960 || y != 76 {
		t.Fatalf("with a dragged banner at the top centre, the row is at %d,%d; want 960,76", x, y)
	}
	// One dragged off to the side does not move the row.
	aside := win.RECT{Left: 100, Top: 8, Right: 500, Bottom: 68}
	if _, y := place([]rowBanner{{width: 400, height: 60}}, 0, aside); y != 8 {
		t.Fatalf("a banner dragged aside moved the row to height %d", y)
	}
}
