package winclip

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestPNGDIBRoundTrip(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	src.SetNRGBA(0, 0, color.NRGBA{255, 0, 0, 255})
	src.SetNRGBA(2, 1, color.NRGBA{0, 0, 255, 128})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, src); err != nil {
		t.Fatal(err)
	}
	v5, dib, err := PNGToDIBs(encoded.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"CF_DIBV5": v5, "CF_DIB": dib} {
		back, err := DIBToPNG(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		img, err := png.Decode(bytes.NewReader(back))
		if err != nil {
			t.Fatal(err)
		}
		if got := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA); got != (color.NRGBA{255, 0, 0, 255}) {
			t.Errorf("%s top-left = %v", name, got)
		}
		if got := color.NRGBAModel.Convert(img.At(2, 1)).(color.NRGBA); got.B != 255 || got.A != 128 {
			t.Errorf("%s bottom-right = %v", name, got)
		}
	}
}

func TestDIBWithoutAlphaIsOpaque(t *testing.T) {
	// 1x1, 32-bit BI_RGB, fourth byte zero.
	dib := make([]byte, 44)
	dib[0], dib[4], dib[8], dib[12], dib[14] = 40, 1, 1, 1, 32
	dib[40], dib[41], dib[42] = 10, 20, 30
	out, err := DIBToPNG(dib)
	if err != nil {
		t.Fatal(err)
	}
	img, _ := png.Decode(bytes.NewReader(out))
	if got := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA); got != (color.NRGBA{30, 20, 10, 255}) {
		t.Fatalf("pixel %v", got)
	}
}

func TestBadDIBsAreRefused(t *testing.T) {
	for _, dib := range [][]byte{nil, make([]byte, 39), append([]byte{40, 0, 0, 0, 0, 0, 0, 0, 1}, make([]byte, 40)...)} {
		if _, err := DIBToPNG(dib); err == nil {
			t.Errorf("DIB %v accepted", dib)
		}
	}
}
