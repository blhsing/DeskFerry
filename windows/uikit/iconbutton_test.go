//go:build windows

package uikit

import (
	"math"
	"testing"

	"github.com/lxn/walk"
)

func TestIconsStayInsideTheLiveArea(t *testing.T) {
	for _, icon := range Icons() {
		if icon.Name() == "" || icon.Empty() {
			t.Fatalf("icon %q has no name or no shapes", icon.Name())
		}
		for _, scale := range []float64{1, 1.25, 1.5, 2, 2.5, 3} {
			side := int(IconGrid*scale + 0.5)
			coverage := icon.coverage(side, side, 0, 0, float64(side)/IconGrid)
			// The live area leaves 2 grid units free on every side.
			margin := int(2 * scale)
			painted, solid := 0, false
			for index, value := range coverage {
				if value <= 0.02 {
					continue
				}
				painted++
				solid = solid || value > 0.9
				x, y := index%side, index/side
				if x < margin || y < margin || x >= side-margin || y >= side-margin {
					t.Fatalf("%s at %.0f%%: paints (%d, %d), outside the live area", icon.Name(), scale*100, x, y)
				}
			}
			if painted < side || !solid {
				t.Errorf("%s at %.0f%%: %d pixels painted, solid stroke %t", icon.Name(), scale*100, painted, solid)
			}
		}
	}
}

func TestOffIconsDifferFromOnIcons(t *testing.T) {
	for _, pair := range [][2]Icon{
		{IconSpeaker, IconSpeakerOff}, {IconMicrophone, IconMicrophoneOff}, {IconClipboardSync, IconClipboardSyncOff},
		{IconFullScreen, IconFullScreenExit}, {IconPlay, IconStop},
	} {
		on := pair[0].coverage(IconGrid, IconGrid, 0, 0, 1)
		off := pair[1].coverage(IconGrid, IconGrid, 0, 0, 1)
		different := 0
		for index := range on {
			if math.Abs(float64(on[index]-off[index])) > 0.5 {
				different++
			}
		}
		if different < 12 {
			t.Errorf("%s and %s differ in only %d pixels at 100%%", pair[0].Name(), pair[1].Name(), different)
		}
	}
}

// contrast is the WCAG contrast ratio of two colours.
func contrast(a, b walk.Color) float64 {
	luminance := func(color walk.Color) float64 {
		channel := func(value byte) float64 {
			v := float64(value) / 255
			if v <= 0.03928 {
				return v / 12.92
			}
			return math.Pow((v+0.055)/1.055, 2.4)
		}
		return 0.2126*channel(color.R()) + 0.7152*channel(color.G()) + 0.0722*channel(color.B())
	}
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func TestIconButtonStatesLookDifferent(t *testing.T) {
	for _, background := range []walk.Color{ColorDarkSurface, ColorSurface, ColorBg} {
		rest := iconButtonLookFor(background, true, false, false, false)
		hover := iconButtonLookFor(background, true, false, true, false)
		pressed := iconButtonLookFor(background, true, false, true, true)
		on := iconButtonLookFor(background, true, true, false, false)
		onHover := iconButtonLookFor(background, true, true, true, false)
		disabled := iconButtonLookFor(background, false, false, true, true)
		disabledOn := iconButtonLookFor(background, false, true, false, false)

		if rest.hasPlate || rest.hasBorder {
			t.Errorf("%v: a resting button must sit directly on the bar", background)
		}
		if !hover.hasPlate || !pressed.hasPlate || hover.plate == pressed.plate || hover.plate == background {
			t.Errorf("%v: hover and pressed need their own plates", background)
		}
		if !on.hasPlate || !on.hasBorder || on.icon == rest.icon || on.plate == hover.plate || on.plate == onHover.plate {
			t.Errorf("%v: an on toggle needs its own plate, outline and icon colour", background)
		}
		if disabled.hasPlate || disabled.icon == rest.icon {
			t.Errorf("%v: a disabled button must be dimmed and must not react to hover", background)
		}
		if !disabledOn.hasBorder || disabledOn.plate == on.plate || disabledOn.icon != disabled.icon {
			t.Errorf("%v: a disabled toggle that is on keeps a faint outline and a dimmed icon", background)
		}
		for name, look := range map[string]iconButtonLook{"rest": rest, "hover": hover, "pressed": pressed, "on": on, "on hover": onHover} {
			under := background
			if look.hasPlate {
				under = look.plate
			}
			if ratio := contrast(look.icon, under); ratio < 4.5 {
				t.Errorf("%v %s: icon contrast %.2f is below 4.5", background, name, ratio)
			}
		}
		if enabled, dimmed := contrast(rest.icon, background), contrast(disabled.icon, background); dimmed > enabled/2 || dimmed < 1.5 {
			t.Errorf("%v: disabled contrast %.2f must be visible and well below enabled %.2f", background, dimmed, enabled)
		}
		if ratio := contrast(on.border, background); ratio < 2 {
			t.Errorf("%v: the on outline's contrast %.2f is too low to see", background, ratio)
		}
	}
}

func TestRenderIconButtonFillsEveryPixel(t *testing.T) {
	look := iconButtonLookFor(ColorDarkSurface, true, true, false, false)
	for _, scale := range []float64{1, 1.5, 2} {
		side := int(IconButtonSize*scale + 0.5)
		image := renderIconButton(side, side, scale, ColorDarkSurface, IconSpeaker, look, true)
		if len(image.pix) != side*side*4 {
			t.Fatalf("scale %.1f: %d bytes for a %d-pixel button", scale, len(image.pix), side)
		}
		corner := walk.RGB(image.pix[2], image.pix[1], image.pix[0])
		if corner != ColorDarkSurface {
			t.Errorf("scale %.1f: the corner outside the rounded plate is %v, not the bar colour", scale, corner)
		}
		centre := (side/2*side + side/2) * 4
		if got := walk.RGB(image.pix[centre+2], image.pix[centre+1], image.pix[centre]); got == ColorDarkSurface {
			t.Errorf("scale %.1f: the plate was not painted", scale)
		}
	}
}
