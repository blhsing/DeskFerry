//go:build windows

package uikit

import (
	"math"

	"github.com/lxn/walk"
)

// Icons are vector drawings on a 20x20 grid: strokes iconStroke units wide
// with round caps and joins. They are rasterised for the exact pixel size
// they are shown at, with every pixel's coverage taken from its distance to
// the shape's edge, so they stay sharp at every DPI instead of being scaled
// bitmaps.
const (
	// IconGrid is the side of the icon design grid.
	IconGrid = 20
	// iconStroke is the stroke weight of every icon, in grid units.
	iconStroke = 1.5
)

type vecKind int

const (
	vecLine    vecKind = iota // a..d: x1, y1, x2, y2; w: stroke width
	vecBox                    // a..d: x, y, width, height; e: radius; w: stroke width
	vecBoxFill                // a..d: x, y, width, height; e: radius
	vecArc                    // a, b: centre; c: radius; d, e: from and to angle; w: stroke width
)

// vecOp is one primitive of an icon. A cut removes coverage instead of
// adding it, which opens a gap around a later stroke.
type vecOp struct {
	kind          vecKind
	cut           bool
	a, b, c, d, e float64
	w             float64
}

// Icon is a vector icon. The zero Icon draws nothing.
type Icon struct {
	name string
	ops  []vecOp
}

// Name identifies the icon in tests and diagnostics.
func (i Icon) Name() string { return i.name }

// Empty reports whether the icon draws nothing.
func (i Icon) Empty() bool { return len(i.ops) == 0 }

func newIcon(name string, groups ...[]vecOp) Icon {
	return Icon{name: name, ops: shapes(groups...)}
}

// shapes joins primitives into one list, drawn in order.
func shapes(groups ...[]vecOp) []vecOp {
	var ops []vecOp
	for _, group := range groups {
		ops = append(ops, group...)
	}
	return ops
}

// stroke is a line from (x1, y1) to (x2, y2).
func stroke(x1, y1, x2, y2 float64) []vecOp {
	return []vecOp{{kind: vecLine, a: x1, b: y1, c: x2, d: y2, w: iconStroke}}
}

// path is a polyline through the points (x, y pairs); closed joins the last
// point to the first.
func path(closed bool, points ...float64) []vecOp {
	var ops []vecOp
	count := len(points) / 2
	for index := 0; index+1 < count; index++ {
		ops = append(ops, stroke(points[index*2], points[index*2+1], points[index*2+2], points[index*2+3])...)
	}
	if closed && count > 2 {
		ops = append(ops, stroke(points[count*2-2], points[count*2-1], points[0], points[1])...)
	}
	return ops
}

// outline is the outline of a rounded rectangle.
func outline(x, y, width, height, radius float64) []vecOp {
	return []vecOp{{kind: vecBox, a: x, b: y, c: width, d: height, e: radius, w: iconStroke}}
}

// ring is the outline of a circle.
func ring(cx, cy, radius float64) []vecOp {
	return outline(cx-radius, cy-radius, radius*2, radius*2, radius)
}

// dot is a filled circle.
func dot(cx, cy, radius float64) []vecOp {
	return []vecOp{{kind: vecBoxFill, a: cx - radius, b: cy - radius, c: radius * 2, d: radius * 2, e: radius}}
}

// arc is part of a circle's outline, from and to in degrees: 0 points right
// and 90 points down.
func arc(cx, cy, radius, from, to float64) []vecOp {
	return []vecOp{{kind: vecArc, a: cx, b: cy, c: radius, d: from, e: to, w: iconStroke}}
}

// gap removes a band width wide along a line, so a stroke drawn there next
// does not touch what is under it.
func gap(x1, y1, x2, y2, width float64) []vecOp {
	return []vecOp{{kind: vecLine, cut: true, a: x1, b: y1, c: x2, d: y2, w: width}}
}

// hole removes a rounded rectangle.
func hole(x, y, width, height, radius float64) []vecOp {
	return []vecOp{{kind: vecBoxFill, cut: true, a: x, b: y, c: width, d: height, e: radius}}
}

// roundRectDistance is the signed distance from (px, py) to the edge of a
// rounded rectangle; it is negative inside.
func roundRectDistance(px, py, x, y, w, h, radius float64) float64 {
	radius = math.Max(0, math.Min(radius, math.Min(w, h)/2))
	qx := math.Abs(px-(x+w/2)) - (w/2 - radius)
	qy := math.Abs(py-(y+h/2)) - (h/2 - radius)
	outside := math.Hypot(math.Max(qx, 0), math.Max(qy, 0))
	return math.Min(math.Max(qx, qy), 0) + outside - radius
}

// segmentDistance is the distance from (px, py) to the segment.
func segmentDistance(px, py, x1, y1, x2, y2 float64) float64 {
	dx, dy := x2-x1, y2-y1
	t := 0.0
	if length := dx*dx + dy*dy; length > 0 {
		t = math.Max(0, math.Min(1, ((px-x1)*dx+(py-y1)*dy)/length))
	}
	return math.Hypot(px-(x1+t*dx), py-(y1+t*dy))
}

// distance is the signed distance, in grid units, from a point to the edge
// of the primitive; it is negative inside.
func (op vecOp) distance(px, py float64) float64 {
	switch op.kind {
	case vecLine:
		return segmentDistance(px, py, op.a, op.b, op.c, op.d) - op.w/2
	case vecBox:
		return math.Abs(roundRectDistance(px, py, op.a, op.b, op.c, op.d, op.e)) - op.w/2
	case vecBoxFill:
		return roundRectDistance(px, py, op.a, op.b, op.c, op.d, op.e)
	case vecArc:
		angle := math.Atan2(py-op.b, px-op.a) * 180 / math.Pi
		turn := math.Mod(angle-op.d, 360)
		if turn < 0 {
			turn += 360
		}
		if turn <= op.e-op.d {
			return math.Abs(math.Hypot(px-op.a, py-op.b)-op.c) - op.w/2
		}
		end := func(degrees float64) float64 {
			radians := degrees * math.Pi / 180
			return math.Hypot(px-(op.a+op.c*math.Cos(radians)), py-(op.b+op.c*math.Sin(radians)))
		}
		return math.Min(end(op.d), end(op.e)) - op.w/2
	}
	return math.Inf(1)
}

// bounds is the box the primitive paints in, in grid units.
func (op vecOp) bounds() (left, top, right, bottom float64) {
	half := op.w / 2
	switch op.kind {
	case vecLine:
		return math.Min(op.a, op.c) - half, math.Min(op.b, op.d) - half, math.Max(op.a, op.c) + half, math.Max(op.b, op.d) + half
	case vecBox, vecBoxFill:
		return op.a - half, op.b - half, op.a + op.c + half, op.b + op.d + half
	case vecArc:
		return op.a - op.c - half, op.b - op.c - half, op.a + op.c + half, op.b + op.c + half
	}
	return 0, 0, 0, 0
}

// coverage rasterises the icon into a width x height pixel box: each value is
// how much of that pixel the icon covers, 0 to 1. The grid is scaled by scale
// pixels per unit and placed with its top-left corner at (originX, originY).
func (i Icon) coverage(width, height int, originX, originY, scale float64) []float32 {
	result := make([]float32, width*height)
	if scale <= 0 {
		return result
	}
	for _, op := range i.ops {
		left, top, right, bottom := op.bounds()
		fromX := max(0, int(math.Floor(originX+left*scale))-1)
		toX := min(width, int(math.Ceil(originX+right*scale))+1)
		fromY := max(0, int(math.Floor(originY+top*scale))-1)
		toY := min(height, int(math.Ceil(originY+bottom*scale))+1)
		for y := fromY; y < toY; y++ {
			for x := fromX; x < toX; x++ {
				px := (float64(x) + 0.5 - originX) / scale
				py := (float64(y) + 0.5 - originY) / scale
				covered := float32(math.Max(0, math.Min(1, 0.5-op.distance(px, py)*scale)))
				index := y*width + x
				if op.cut {
					result[index] = min(result[index], 1-covered)
				} else {
					result[index] = max(result[index], covered)
				}
			}
		}
	}
	return result
}

// pixmap is a top-down image of opaque BGRA pixels, the layout of a 32-bit
// DIB section.
type pixmap struct {
	width  int
	height int
	pix    []byte
}

func newPixmap(width, height int, background walk.Color) *pixmap {
	p := &pixmap{width: width, height: height, pix: make([]byte, width*height*4)}
	blue, green, red := background.B(), background.G(), background.R()
	for index := 0; index < len(p.pix); index += 4 {
		p.pix[index], p.pix[index+1], p.pix[index+2], p.pix[index+3] = blue, green, red, 255
	}
	return p
}

func (p *pixmap) blend(index int, color walk.Color, alpha float64) {
	if alpha <= 0 {
		return
	}
	alpha = math.Min(alpha, 1)
	keep := 1 - alpha
	pixel := p.pix[index : index+4 : index+4]
	pixel[0] = byte(float64(color.B())*alpha + float64(pixel[0])*keep + 0.5)
	pixel[1] = byte(float64(color.G())*alpha + float64(pixel[1])*keep + 0.5)
	pixel[2] = byte(float64(color.R())*alpha + float64(pixel[2])*keep + 0.5)
}

// fillRoundRect paints an anti-aliased rounded rectangle.
func (p *pixmap) fillRoundRect(x, y, w, h, radius float64, color walk.Color) {
	if w <= 0 || h <= 0 {
		return
	}
	for row := max(0, int(math.Floor(y))); row < min(p.height, int(math.Ceil(y+h))); row++ {
		for column := max(0, int(math.Floor(x))); column < min(p.width, int(math.Ceil(x+w))); column++ {
			distance := roundRectDistance(float64(column)+0.5, float64(row)+0.5, x, y, w, h, radius)
			p.blend((row*p.width+column)*4, color, 0.5-distance)
		}
	}
}

// strokeRoundRect paints an anti-aliased outline, thickness wide, just inside
// the rounded rectangle.
func (p *pixmap) strokeRoundRect(x, y, w, h, radius, thickness float64, color walk.Color) {
	if w <= 0 || h <= 0 || thickness <= 0 {
		return
	}
	for row := max(0, int(math.Floor(y))); row < min(p.height, int(math.Ceil(y+h))); row++ {
		for column := max(0, int(math.Floor(x))); column < min(p.width, int(math.Ceil(x+w))); column++ {
			distance := roundRectDistance(float64(column)+0.5, float64(row)+0.5, x, y, w, h, radius)
			// Inside the shape and no deeper than the thickness.
			alpha := math.Min(0.5-distance, 0.5+distance+thickness)
			p.blend((row*p.width+column)*4, color, alpha)
		}
	}
}

// drawIcon paints the icon in color, its grid scaled to size pixels with the
// top-left corner at (x, y).
func (p *pixmap) drawIcon(icon Icon, x, y, size int, color walk.Color) {
	if icon.Empty() || size <= 0 {
		return
	}
	coverage := icon.coverage(p.width, p.height, float64(x), float64(y), float64(size)/IconGrid)
	for index, covered := range coverage {
		if covered > 0 {
			p.blend(index*4, color, float64(covered))
		}
	}
}
