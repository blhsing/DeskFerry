package screenview

import (
	"image"
	"testing"
)

func TestSameComputer(t *testing.T) {
	for _, test := range []struct {
		a, b string
		want bool
	}{
		{"blhsing-px13", "BLHSING-PX13", true},
		{" m50-ben_hsing ", "m50-ben_hsing", true},
		{"blhsing-px13", "m50-ben_hsing", false},
		{"", "", false},
	} {
		if got := sameComputer(test.a, test.b); got != test.want {
			t.Errorf("sameComputer(%q, %q) = %v, want %v", test.a, test.b, got, test.want)
		}
	}
}

func TestPaintMasksBlacksOutACopy(t *testing.T) {
	frame := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for i := range frame.Pix {
		frame.Pix[i] = 200
	}
	if got := paintMasks(frame, nil, nil, nil); got != frame {
		t.Fatal("with nothing to hide the frame itself should be used")
	}
	var noted image.Rectangle
	masked := paintMasks(frame, nil, []image.Rectangle{image.Rect(10, 5, 30, 25), image.Rect(35, 0, 60, 2)}, func(_ *image.RGBA, area image.Rectangle) { noted = area })
	if masked == frame {
		t.Fatal("the frame was painted in place")
	}
	if frame.Pix[frame.PixOffset(15, 10)] != 200 {
		t.Fatal("the source frame changed")
	}
	if c := masked.RGBAAt(15, 10); c.R != 0 || c.G != 0 || c.B != 0 || c.A != 255 {
		t.Fatalf("inside the area: %v, want black", c)
	}
	if c := masked.RGBAAt(5, 5); c.R != 200 {
		t.Fatalf("outside the area: %v, want the frame", c)
	}
	if c := masked.RGBAAt(39, 1); c.R != 0 {
		t.Fatalf("an area running past the frame was not clipped and painted: %v", c)
	}
	if noted != image.Rect(10, 5, 30, 25) {
		t.Fatalf("the note went to %v, want the largest area", noted)
	}
}
