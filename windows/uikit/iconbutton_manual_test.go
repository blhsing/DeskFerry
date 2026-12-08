//go:build windows

package uikit

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"

	"github.com/lxn/walk"
)

// TestManualIconSheet renders every icon button in every state at 100%,
// 125%, 150%, 200% and 250% scale into one PNG, for looking at the icon set
// without opening a window. Set DESKFERRY_MANUAL_ICON_SHEET to the PNG path.
func TestManualIconSheet(t *testing.T) {
	target := os.Getenv("DESKFERRY_MANUAL_ICON_SHEET")
	if target == "" {
		t.Skip("set DESKFERRY_MANUAL_ICON_SHEET to a PNG path to render the icon sheet")
	}
	scales := []float64{1, 1.25, 1.5, 2, 2.5}
	states := []struct{ enabled, checked, hover, pressed, focus bool }{
		{enabled: true},
		{enabled: true, hover: true},
		{enabled: true, hover: true, pressed: true},
		{enabled: true, checked: true},
		{enabled: true, checked: true, hover: true},
		{enabled: true, focus: true},
		{},
		{checked: true},
	}
	icons := Icons()
	const gap = 6
	width, height := gap, gap
	for _, scale := range scales {
		side := int(IconButtonSize*scale + 0.5)
		width = max(width, gap+len(icons)*(side+gap))
		height += 2 * len(states) * (side + gap)
	}
	sheet := image.NewRGBA(image.Rect(0, 0, width, height))
	y := gap
	for _, background := range []walk.Color{ColorDarkSurface, ColorSurface} {
		for _, scale := range scales {
			side := int(IconButtonSize*scale + 0.5)
			for _, state := range states {
				for row := y - gap/2; row < y+side+gap/2 && row < height; row++ {
					for column := 0; column < width; column++ {
						sheet.SetRGBA(column, row, color.RGBA{background.R(), background.G(), background.B(), 255})
					}
				}
				for index, icon := range icons {
					look := iconButtonLookFor(background, state.enabled, state.checked, state.hover, state.pressed)
					button := renderIconButton(side, side, scale, background, icon, look, state.focus)
					x := gap + index*(side+gap)
					for row := 0; row < side; row++ {
						for column := 0; column < side; column++ {
							pixel := button.pix[(row*side+column)*4:]
							sheet.SetRGBA(x+column, y+row, color.RGBA{pixel[2], pixel[1], pixel[0], 255})
						}
					}
				}
				y += side + gap
			}
		}
	}
	file, err := os.Create(target)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := png.Encode(file, sheet); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s (%dx%d)", target, width, height)
}
