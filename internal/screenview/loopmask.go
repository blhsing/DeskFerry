package screenview

import (
	"image"
	"strings"
)

// When two PCs view each other, each captures its own viewer window showing
// the other, which shows its viewer of the first, and so on without end. A
// Windows Screen Viewer tags its picture windows with the name of the Work
// PC they show (the host name in its hello); the capture helper finds the
// tags naming the PC that is viewing this one and sends the session a copy
// of the frame with those pictures blacked out and a note in the middle.

// ViewerTagOf and ViewerTagCanvas are the window properties a viewer window
// carries: a global atom with the lower-case name of the Work PC it shows,
// and the handle of the window its picture is drawn in.
const (
	ViewerTagOf     = "DeskFerryViewerOf"
	ViewerTagCanvas = "DeskFerryViewerCanvas"
)

// LoopMasker is implemented by sources that can black out this PC's own
// viewers of the PC named viewer, which would otherwise repeat endlessly.
type LoopMasker interface {
	// MaskLoops returns frame, or a copy with those viewers blacked out,
	// and whether the blacked-out areas changed since the last call.
	MaskLoops(viewer string, frame *image.RGBA) (*image.RGBA, bool)
}

// sameComputer reports whether two computer names name the same PC.
func sameComputer(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	return a != "" && strings.EqualFold(a, b)
}

// loopNote is the text drawn in the middle of a blacked-out viewer.
func loopNote(viewer string) string {
	return "Hidden: this shows " + viewer + ", which is viewing this PC, so it would repeat endlessly."
}

// paintMasks returns a copy of frame with each area (frame pixels) filled
// with black, and note drawn in the middle of the largest by drawNote, or
// frame itself when there are none. buffer is reused when it fits.
func paintMasks(frame, buffer *image.RGBA, areas []image.Rectangle, drawNote func(dst *image.RGBA, area image.Rectangle)) *image.RGBA {
	if len(areas) == 0 {
		return frame
	}
	if buffer == nil || buffer.Bounds() != frame.Bounds() {
		buffer = image.NewRGBA(frame.Bounds())
	}
	copy(buffer.Pix, frame.Pix)
	largest := image.Rectangle{}
	for _, area := range areas {
		area = area.Intersect(buffer.Bounds())
		if area.Empty() {
			continue
		}
		for y := area.Min.Y; y < area.Max.Y; y++ {
			row := buffer.Pix[buffer.PixOffset(area.Min.X, y):buffer.PixOffset(area.Max.X, y)]
			for i := 0; i < len(row); i += 4 {
				row[i], row[i+1], row[i+2], row[i+3] = 0, 0, 0, 255
			}
		}
		if area.Dx()*area.Dy() > largest.Dx()*largest.Dy() {
			largest = area
		}
	}
	if drawNote != nil && !largest.Empty() {
		drawNote(buffer, largest)
	}
	return buffer
}
