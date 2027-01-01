package svgx

import (
	"errors"
	"math"
	"math/bits"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pngx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

type scanEdge struct {
	yMin     float64
	yMax     float64
	xAtYMin  float64
	invSlope float64
	dir      int
}

type activeCross struct {
	x   float64
	dir int
}

// InspectJSON returns the canonical JSON summary of a parsed SVG Document.
func InspectJSON(doc *Document) *jsonx.Value {
	obj := jsonx.ObjectVal()
	if doc == nil {
		return obj
	}
	obj.ObjSet("width", jsonx.IntVal(int64(math.Round(doc.Width))))
	obj.ObjSet("height", jsonx.IntVal(int64(math.Round(doc.Height))))
	obj.ObjSet("shapes", jsonx.IntVal(int64(len(doc.Shapes))))
	obj.ObjSet("paths", jsonx.IntVal(int64(doc.PathsCount)))
	gradCount := 0
	if doc.Gradients != nil {
		gradCount = doc.Gradients.Len()
	}
	obj.ObjSet("gradients", jsonx.IntVal(int64(gradCount)))
	return obj
}

// Rasterize renders doc into a width x height RGBA8 pngx.Image with background color bg.
func Rasterize(doc *Document, width, height int, bg Color) (*pngx.Image, error) {
	if doc == nil {
		return nil, errors.New("svgx: nil document")
	}
	if width <= 0 {
		width = int(math.Round(doc.Width))
	}
	if height <= 0 {
		height = int(math.Round(doc.Height))
	}
	if width <= 0 || height <= 0 || width*height > pngx.MaxPixels {
		return nil, errors.New("svgx: invalid raster dimensions")
	}

	// Premultiplied RGBA buffer (R, G, B, A).
	buf := make([]float64, width*height*4)
	if bg.A > 0 {
		rP := bg.R * bg.A
		gP := bg.G * bg.A
		bP := bg.B * bg.A
		for i := 0; i < width*height; i++ {
			off := i * 4
			buf[off] = rP
			buf[off+1] = gP
			buf[off+2] = bP
			buf[off+3] = bg.A
		}
	}

	rootM := computeViewBoxMatrix(doc, width, height)
	covMask := make([]uint16, width)

	for _, sh := range doc.Shapes {
		fullM := rootM.Mul(sh.Transform)
		op := clamp01(sh.Style.Opacity)
		if op <= 0 {
			continue
		}

		// Compute transformed local subpaths for bounding box & fill.
		xSubpaths := transformSubpaths(sh.Subpaths, fullM)

		// 1. Fill
		if sh.Style.Fill.Kind != PaintNone && sh.Style.FillOpacity > 0 {
			edges, minY, maxY := buildEdgesFromSubpaths(xSubpaths, true)
			if len(edges) > 0 {
				bbox := subpathsBBox(xSubpaths)
				alphaMul := op * sh.Style.FillOpacity
				rasterizeEdges(buf, covMask, width, height, edges, minY, maxY, sh.Style.FillRule, sh.Style.Fill, alphaMul, bbox, fullM, doc)
			}
		}

		// 2. Stroke
		if sh.Style.Stroke.Kind != PaintNone && sh.Style.StrokeOpacity > 0 && sh.Style.StrokeWidth > 0 {
			strokeSubs := expandStrokeSubpaths(sh.Subpaths, sh.Style.StrokeWidth, sh.Style.StrokeCap, sh.Style.StrokeJoin, sh.Style.MiterLimit)
			if len(strokeSubs) > 0 {
				xStroke := transformSubpaths(strokeSubs, fullM)
				edges, minY, maxY := buildEdgesFromSubpaths(xStroke, true)
				if len(edges) > 0 {
					bbox := subpathsBBox(xStroke)
					alphaMul := op * sh.Style.StrokeOpacity
					rasterizeEdges(buf, covMask, width, height, edges, minY, maxY, FillNonZero, sh.Style.Stroke, alphaMul, bbox, fullM, doc)
				}
			}
		}
	}

	rgba := make([]byte, width*height*4)
	for i := 0; i < width*height; i++ {
		off := i * 4
		a := clamp01(buf[off+3])
		var r, g, b float64
		if a > 1e-6 {
			r = clamp01(buf[off] / a)
			g = clamp01(buf[off+1] / a)
			b = clamp01(buf[off+2] / a)
		}
		rgba[off] = uint8(math.Round(r * 255.0))
		rgba[off+1] = uint8(math.Round(g * 255.0))
		rgba[off+2] = uint8(math.Round(b * 255.0))
		rgba[off+3] = uint8(math.Round(a * 255.0))
	}

	return &pngx.Image{
		Width:  width,
		Height: height,
		RGBA:   rgba,
	}, nil
}

func computeViewBoxMatrix(doc *Document, width, height int) Matrix2D {
	w := float64(width)
	h := float64(height)
	if doc.HasViewBox && doc.ViewBox[2] > 0 && doc.ViewBox[3] > 0 {
		vx, vy, vw, vh := doc.ViewBox[0], doc.ViewBox[1], doc.ViewBox[2], doc.ViewBox[3]
		sx := w / vw
		sy := h / vh
		sc := math.Min(sx, sy)
		tx := (w - vw*sc) * 0.5
		ty := (h - vh*sc) * 0.5
		return Translate(tx, ty).Mul(Scale(sc, sc)).Mul(Translate(-vx, -vy))
	}
	dw := doc.Width
	dh := doc.Height
	if dw <= 0 {
		dw = w
	}
	if dh <= 0 {
		dh = h
	}
	if math.Abs(dw-w) < 1e-9 && math.Abs(dh-h) < 1e-9 {
		return IdentityMatrix()
	}
	return Scale(w/dw, h/dh)
}

func transformSubpaths(subs []Subpath, m Matrix2D) []Subpath {
	out := make([]Subpath, len(subs))
	for i, sp := range subs {
		pts := make([]Vec2, len(sp.Points))
		for j, p := range sp.Points {
			x, y := m.TransformPoint(p.X, p.Y)
			pts[j] = Vec2{x, y}
		}
		out[i] = Subpath{Points: pts, Closed: sp.Closed}
	}
	return out
}

func subpathsBBox(subs []Subpath) (bbox [4]float64) {
	first := true
	for _, sp := range subs {
		for _, p := range sp.Points {
			if first {
				bbox = [4]float64{p.X, p.Y, p.X, p.Y}
				first = false
			} else {
				if p.X < bbox[0] {
					bbox[0] = p.X
				}
				if p.Y < bbox[1] {
					bbox[1] = p.Y
				}
				if p.X > bbox[2] {
					bbox[2] = p.X
				}
				if p.Y > bbox[3] {
					bbox[3] = p.Y
				}
			}
		}
	}
	return bbox
}

func buildEdgesFromSubpaths(subs []Subpath, forceClose bool) ([]scanEdge, float64, float64) {
	var edges []scanEdge
	minY := math.Inf(1)
	maxY := math.Inf(-1)

	addSeg := func(a, b Vec2) {
		if a.Y == b.Y {
			return
		}
		var e scanEdge
		if a.Y < b.Y {
			e = scanEdge{
				yMin:     a.Y,
				yMax:     b.Y,
				xAtYMin:  a.X,
				invSlope: (b.X - a.X) / (b.Y - a.Y),
				dir:      1,
			}
		} else {
			e = scanEdge{
				yMin:     b.Y,
				yMax:     a.Y,
				xAtYMin:  b.X,
				invSlope: (a.X - b.X) / (a.Y - b.Y),
				dir:      -1,
			}
		}
		if e.yMin < minY {
			minY = e.yMin
		}
		if e.yMax > maxY {
			maxY = e.yMax
		}
		edges = append(edges, e)
	}

	for _, sp := range subs {
		if len(sp.Points) < 2 {
			continue
		}
		for i := 0; i+1 < len(sp.Points); i++ {
			addSeg(sp.Points[i], sp.Points[i+1])
		}
		if sp.Closed || forceClose {
			addSeg(sp.Points[len(sp.Points)-1], sp.Points[0])
		}
	}
	sortx.SortStable(edges, func(a, b scanEdge) int {
		if a.yMin < b.yMin {
			return -1
		}
		if a.yMin > b.yMin {
			return 1
		}
		return 0
	})
	return edges, minY, maxY
}

func rasterizeEdges(
	buf []float64,
	covMask []uint16,
	width, height int,
	edges []scanEdge,
	minY, maxY float64,
	rule FillRule,
	paint Paint,
	alphaMul float64,
	bbox [4]float64,
	shapeTransform Matrix2D,
	doc *Document,
) {
	yStart := int(math.Floor(minY))
	yEnd := int(math.Ceil(maxY))
	if yStart < 0 {
		yStart = 0
	}
	if yEnd >= height {
		yEnd = height - 1
	}
	if yStart > yEnd {
		return
	}

	var grad *LinearGradient
	var gradStops []GradStop
	var gradInv Matrix2D
	var gradOK bool
	if paint.Kind == PaintGradient && doc != nil && doc.Gradients != nil {
		if g, ok := doc.Gradients.Get(paint.GradientID); ok && len(g.Stops) > 0 {
			grad = g
			gradStops = make([]GradStop, len(g.Stops))
			copy(gradStops, g.Stops)
			sortx.SortStable(gradStops, func(a, b GradStop) int {
				if a.Offset < b.Offset {
					return -1
				}
				if a.Offset > b.Offset {
					return 1
				}
				return 0
			})
			if g.Units == GradUserSpace {
				gradInv, gradOK = shapeTransform.Mul(g.Transform).Invert()
			} else {
				gradInv, gradOK = g.Transform.Invert()
			}
		}
	}

	var active []activeCross
	subXOff := [4]float64{0.125, 0.375, 0.625, 0.875}
	subYOff := [4]float64{0.125, 0.375, 0.625, 0.875}

	for y := yStart; y <= yEnd; y++ {
		minPx := width
		maxPx := -1

		for sy := 0; sy < 4; sy++ {
			ySub := float64(y) + subYOff[sy]
			active = active[:0]
			for i := 0; i < len(edges); i++ {
				e := edges[i]
				if e.yMin > ySub {
					break
				}
				if ySub < e.yMax {
					x := e.xAtYMin + (ySub-e.yMin)*e.invSlope
					active = append(active, activeCross{x: x, dir: e.dir})
				}
			}
			if len(active) < 2 {
				continue
			}
			// Insertion sort on tiny active slice.
			for i := 1; i < len(active); i++ {
				cur := active[i]
				j := i - 1
				for j >= 0 && active[j].x > cur.x {
					active[j+1] = active[j]
					j--
				}
				active[j+1] = cur
			}

			winding := 0
			rowShift := uint(sy * 4)
			for i := 0; i+1 < len(active); i++ {
				winding += active[i].dir
				var inside bool
				if rule == FillEvenOdd {
					inside = (winding & 1) != 0
				} else {
					inside = winding != 0
				}
				if !inside {
					continue
				}
				x0 := active[i].x
				x1 := active[i+1].x
				if x1 <= 0 || x0 >= float64(width) {
					continue
				}
				px0 := int(math.Floor(x0))
				px1 := int(math.Floor(x1))
				if px0 < 0 {
					px0 = 0
				}
				if px1 >= width {
					px1 = width - 1
				}
				if px0 < minPx {
					minPx = px0
				}
				if px1 > maxPx {
					maxPx = px1
				}
				for px := px0; px <= px1; px++ {
					fx := float64(px)
					if fx+0.125 >= x0 && fx+0.875 < x1 {
						covMask[px] |= uint16(0xF) << rowShift
						continue
					}
					var bits4 uint16
					for sx := 0; sx < 4; sx++ {
						xc := fx + subXOff[sx]
						if xc >= x0 && xc < x1 {
							bits4 |= 1 << uint(sx)
						}
					}
					covMask[px] |= bits4 << rowShift
				}
			}
		}

		if minPx > maxPx {
			continue
		}
		rowBase := y * width * 4
		for px := minPx; px <= maxPx; px++ {
			m := covMask[px]
			if m == 0 {
				continue
			}
			covMask[px] = 0
			cov := float64(bits.OnesCount16(m)) / 16.0

			var src Color
			if grad != nil && gradOK {
				src = sampleLinearGradient(grad, gradStops, gradInv, float64(px)+0.5, float64(y)+0.5, bbox)
			} else if paint.Kind == PaintColor {
				src = paint.Color
			} else {
				src = Color{0, 0, 0, 1}
			}

			sa := clamp01(src.A * alphaMul * cov)
			if sa <= 0 {
				continue
			}
			sr := src.R * sa
			sg := src.G * sa
			sb := src.B * sa

			off := rowBase + px*4
			invSA := 1.0 - sa
			buf[off] = sr + buf[off]*invSA
			buf[off+1] = sg + buf[off+1]*invSA
			buf[off+2] = sb + buf[off+2]*invSA
			buf[off+3] = sa + buf[off+3]*invSA
		}
	}
}

func sampleLinearGradient(g *LinearGradient, stops []GradStop, inv Matrix2D, px, py float64, bbox [4]float64) Color {
	var x1, y1, x2, y2 float64
	if g.Units == GradUserSpace {
		px, py = inv.TransformPoint(px, py)
		x1, y1, x2, y2 = g.X1, g.Y1, g.X2, g.Y2
	} else {
		bw := bbox[2] - bbox[0]
		bh := bbox[3] - bbox[1]
		if bw < 1e-9 {
			bw = 1.0
		}
		if bh < 1e-9 {
			bh = 1.0
		}
		nx := (px - bbox[0]) / bw
		ny := (py - bbox[1]) / bh
		px, py = inv.TransformPoint(nx, ny)
		x1, y1, x2, y2 = g.X1, g.Y1, g.X2, g.Y2
	}
	dx := x2 - x1
	dy := y2 - y1
	den := dx*dx + dy*dy
	t := 0.0
	if den > 1e-12 {
		t = ((px-x1)*dx + (py-y1)*dy) / den
	}
	t = clamp01(t)
	if len(stops) == 1 || t <= stops[0].Offset {
		return stops[0].Color
	}
	last := stops[len(stops)-1]
	if t >= last.Offset {
		return last.Color
	}
	for i := 0; i+1 < len(stops); i++ {
		a := stops[i]
		b := stops[i+1]
		if t >= a.Offset && t <= b.Offset {
			span := b.Offset - a.Offset
			u := 0.0
			if span > 1e-12 {
				u = (t - a.Offset) / span
			}
			return Color{
				R: a.Color.R + (b.Color.R-a.Color.R)*u,
				G: a.Color.G + (b.Color.G-a.Color.G)*u,
				B: a.Color.B + (b.Color.B-a.Color.B)*u,
				A: a.Color.A + (b.Color.A-a.Color.A)*u,
			}
		}
	}
	return last.Color
}

func expandStrokeSubpaths(subs []Subpath, strokeWidth float64, capStyle LineCap, joinStyle LineJoin, miterLimit float64) []Subpath {
	hw := strokeWidth * 0.5
	if hw <= 0 {
		return nil
	}
	var out []Subpath
	for _, sp := range subs {
		pts := cleanDuplicatePts(sp.Points)
		if len(pts) < 2 {
			continue
		}
		nSegs := len(pts) - 1
		if sp.Closed {
			nSegs = len(pts)
		}
		type segNorm struct {
			a, b Vec2
			nx, ny float64
			dx, dy float64
		}
		segs := make([]segNorm, 0, nSegs)
		for i := 0; i < nSegs; i++ {
			a := pts[i]
			b := pts[(i+1)%len(pts)]
			dx := b.X - a.X
			dy := b.Y - a.Y
			l := math.Hypot(dx, dy)
			if l < 1e-9 {
				continue
			}
			ux, uy := dx/l, dy/l
			segs = append(segs, segNorm{
				a: a, b: b,
				dx: ux, dy: uy,
				nx: -uy * hw, ny: ux * hw,
			})
		}
		if len(segs) == 0 {
			continue
		}

		for _, sg := range segs {
			out = append(out, Subpath{
				Points: []Vec2{
					{sg.a.X + sg.nx, sg.a.Y + sg.ny},
					{sg.b.X + sg.nx, sg.b.Y + sg.ny},
					{sg.b.X - sg.nx, sg.b.Y - sg.ny},
					{sg.a.X - sg.nx, sg.a.Y - sg.ny},
				},
				Closed: true,
			})
		}

		// End caps for open subpaths
		if !sp.Closed {
			first := segs[0]
			last := segs[len(segs)-1]
			out = appendCap(out, first.a, -first.dx, -first.dy, hw, capStyle)
			out = appendCap(out, last.b, last.dx, last.dy, hw, capStyle)
		}

		// Line joins
		joinCount := len(segs) - 1
		if sp.Closed {
			joinCount = len(segs)
		}
		for i := 0; i < joinCount; i++ {
			s1 := segs[i]
			s2 := segs[(i+1)%len(segs)]
			p := s1.b
			cross := s1.dx*s2.dy - s1.dy*s2.dx
			if math.Abs(cross) < 1e-7 {
				continue
			}
			sign := 1.0
			if cross > 0 {
				sign = -1.0
			}
			n1 := Vec2{s1.nx * sign, s1.ny * sign}
			n2 := Vec2{s2.nx * sign, s2.ny * sign}
			p1 := Vec2{p.X + n1.X, p.Y + n1.Y}
			p2 := Vec2{p.X + n2.X, p.Y + n2.Y}

			switch joinStyle {
			case JoinRound:
				out = append(out, arcFanSubpath(p, n1, n2, hw, sign < 0))
			case JoinMiter:
				// Miter intersection of p1 + t*d1 and p2 - u*d2
				dot := s1.dx*s2.dx + s1.dy*s2.dy
				sinHalf := math.Sqrt(math.Max(0, (1.0+dot)*0.5))
				if sinHalf > 1e-6 && (1.0/sinHalf) <= miterLimit {
					// Miter point M: bisector direction
					bx := n1.X + n2.X
					by := n1.Y + n2.Y
					bl := math.Hypot(bx, by)
					if bl > 1e-9 {
						ml := hw / sinHalf
						mx := p.X + (bx/bl)*ml
						my := p.Y + (by/bl)*ml
						out = append(out, Subpath{Points: []Vec2{p, p1, {mx, my}, p2}, Closed: true})
						continue
					}
				}
				out = append(out, Subpath{Points: []Vec2{p, p1, p2}, Closed: true})
			default: // JoinBevel
				out = append(out, Subpath{Points: []Vec2{p, p1, p2}, Closed: true})
			}
		}
	}
	return out
}

func cleanDuplicatePts(pts []Vec2) []Vec2 {
	if len(pts) == 0 {
		return nil
	}
	out := []Vec2{pts[0]}
	for i := 1; i < len(pts); i++ {
		prev := out[len(out)-1]
		if math.Hypot(pts[i].X-prev.X, pts[i].Y-prev.Y) > 1e-9 {
			out = append(out, pts[i])
		}
	}
	return out
}

func appendCap(out []Subpath, center Vec2, dx, dy, hw float64, capStyle LineCap) []Subpath {
	switch capStyle {
	case CapSquare:
		nx, ny := -dy*hw, dx*hw
		ex, ey := center.X+dx*hw, center.Y+dy*hw
		out = append(out, Subpath{
			Points: []Vec2{
				{center.X + nx, center.Y + ny},
				{ex + nx, ey + ny},
				{ex - nx, ey - ny},
				{center.X - nx, center.Y - ny},
			},
			Closed: true,
		})
	case CapRound:
		baseAng := math.Atan2(-dx, dy)
		pts := make([]Vec2, 0, 14)
		for k := 0; k <= 12; k++ {
			a := baseAng + math.Pi*float64(k)/12.0
			pts = append(pts, Vec2{center.X + hw*math.Cos(a), center.Y + hw*math.Sin(a)})
		}
		out = append(out, Subpath{Points: pts, Closed: true})
	}
	return out
}

func arcFanSubpath(center, n1, n2 Vec2, hw float64, ccw bool) Subpath {
	a1 := math.Atan2(n1.Y, n1.X)
	a2 := math.Atan2(n2.Y, n2.X)
	da := a2 - a1
	if ccw {
		for da < 0 {
			da += 2 * math.Pi
		}
	} else {
		for da > 0 {
			da -= 2 * math.Pi
		}
	}
	steps := int(math.Ceil(math.Abs(da) / (math.Pi / 12.0)))
	if steps < 2 {
		steps = 2
	}
	pts := make([]Vec2, 0, steps+2)
	pts = append(pts, center)
	for k := 0; k <= steps; k++ {
		a := a1 + da*float64(k)/float64(steps)
		pts = append(pts, Vec2{center.X + hw*math.Cos(a), center.Y + hw*math.Sin(a)})
	}
	return Subpath{Points: pts, Closed: true}
}
