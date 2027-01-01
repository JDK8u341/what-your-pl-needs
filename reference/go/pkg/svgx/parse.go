package svgx

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/xmlx"
)

// Vec2 represents a 2D point in floating-point coordinates.
type Vec2 struct {
	X, Y float64
}

// Color represents straight RGBA values in [0, 1].
type Color struct {
	R, G, B, A float64
}

// FillRule controls interior winding classification.
type FillRule uint8

const (
	FillNonZero FillRule = iota
	FillEvenOdd
)

// LineCap controls stroke end caps.
type LineCap uint8

const (
	CapButt LineCap = iota
	CapRound
	CapSquare
)

// LineJoin controls stroke segment corners.
type LineJoin uint8

const (
	JoinMiter LineJoin = iota
	JoinRound
	JoinBevel
)

// PaintKind identifies solid color vs gradient vs none.
type PaintKind uint8

const (
	PaintNone PaintKind = iota
	PaintColor
	PaintGradient
)

// Paint describes fill or stroke paint.
type Paint struct {
	Kind       PaintKind
	Color      Color
	GradientID string
}

// GradStop represents a linear gradient color stop.
type GradStop struct {
	Offset float64
	Color  Color
}

// GradientUnits selects objectBoundingBox vs userSpaceOnUse.
type GradientUnits uint8

const (
	GradObjBBox GradientUnits = iota
	GradUserSpace
)

// LinearGradient defines an SVG <linearGradient>.
type LinearGradient struct {
	ID       string
	X1, Y1   float64
	X2, Y2   float64
	Units    GradientUnits
	HasX1    bool
	HasY1    bool
	HasX2    bool
	HasY2    bool
	X1Pct    bool
	Y1Pct    bool
	X2Pct    bool
	Y2Pct    bool
	Stops    []GradStop
	Transform Matrix2D
}

// Subpath is a sequence of polyline vertices (closed if Closed is true).
type Subpath struct {
	Points []Vec2
	Closed bool
}

// ShapeStyle holds inherited paint & stroke attributes for a shape.
type ShapeStyle struct {
	Fill         Paint
	FillRule     FillRule
	FillOpacity  float64
	Stroke       Paint
	StrokeWidth  float64
	StrokeCap    LineCap
	StrokeJoin   LineJoin
	MiterLimit   float64
	StrokeOpacity float64
	Opacity      float64
}

// Shape represents a single flattened vector shape in local coordinates + cumulative transform.
type Shape struct {
	IsPath    bool
	Subpaths  []Subpath
	Transform Matrix2D
	Style     ShapeStyle
}

// Document represents a parsed SVG-subset document.
type Document struct {
	Width      float64
	Height     float64
	HasWidth   bool
	HasHeight  bool
	HasViewBox bool
	ViewBox    [4]float64 // minx, miny, vw, vh
	Shapes     []Shape
	PathsCount int
	Gradients  *mapx.Map[string, *LinearGradient]
}

type groupState struct {
	transform Matrix2D
	style     ShapeStyle
	inDefs    bool
}

func defaultStyle() ShapeStyle {
	return ShapeStyle{
		Fill:          Paint{Kind: PaintColor, Color: Color{0, 0, 0, 1}},
		FillRule:      FillNonZero,
		FillOpacity:   1.0,
		Stroke:        Paint{Kind: PaintNone},
		StrokeWidth:   1.0,
		StrokeCap:     CapButt,
		StrokeJoin:    JoinMiter,
		MiterLimit:    4.0,
		StrokeOpacity: 1.0,
		Opacity:       1.0,
	}
}

// ParseColor parses #RGB, #RRGGBB, #RRGGBBAA, rgb(), rgba(), and standard named colors.
func ParseColor(raw string) (Color, bool) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return Color{}, false
	}
	if s[0] == '#' {
		hexStr := s[1:]
		switch len(hexStr) {
		case 3:
			r, ok1 := parseHexDigit(hexStr[0])
			g, ok2 := parseHexDigit(hexStr[1])
			b, ok3 := parseHexDigit(hexStr[2])
			if !ok1 || !ok2 || !ok3 {
				return Color{}, false
			}
			return Color{
				R: float64(r*17) / 255.0,
				G: float64(g*17) / 255.0,
				B: float64(b*17) / 255.0,
				A: 1.0,
			}, true
		case 4:
			r, ok1 := parseHexDigit(hexStr[0])
			g, ok2 := parseHexDigit(hexStr[1])
			b, ok3 := parseHexDigit(hexStr[2])
			a, ok4 := parseHexDigit(hexStr[3])
			if !ok1 || !ok2 || !ok3 || !ok4 {
				return Color{}, false
			}
			return Color{
				R: float64(r*17) / 255.0,
				G: float64(g*17) / 255.0,
				B: float64(b*17) / 255.0,
				A: float64(a*17) / 255.0,
			}, true
		case 6:
			r, ok1 := parseHexByte(hexStr[0:2])
			g, ok2 := parseHexByte(hexStr[2:4])
			b, ok3 := parseHexByte(hexStr[4:6])
			if !ok1 || !ok2 || !ok3 {
				return Color{}, false
			}
			return Color{R: float64(r) / 255.0, G: float64(g) / 255.0, B: float64(b) / 255.0, A: 1.0}, true
		case 8:
			r, ok1 := parseHexByte(hexStr[0:2])
			g, ok2 := parseHexByte(hexStr[2:4])
			b, ok3 := parseHexByte(hexStr[4:6])
			a, ok4 := parseHexByte(hexStr[6:8])
			if !ok1 || !ok2 || !ok3 || !ok4 {
				return Color{}, false
			}
			return Color{R: float64(r) / 255.0, G: float64(g) / 255.0, B: float64(b) / 255.0, A: float64(a) / 255.0}, true
		default:
			return Color{}, false
		}
	}

	if strings.HasPrefix(s, "rgb(") && strings.HasSuffix(s, ")") {
		inner := s[4 : len(s)-1]
		parts := strings.Split(inner, ",")
		if len(parts) != 3 {
			return Color{}, false
		}
		r, ok1 := parseColorComponent(parts[0])
		g, ok2 := parseColorComponent(parts[1])
		b, ok3 := parseColorComponent(parts[2])
		if !ok1 || !ok2 || !ok3 {
			return Color{}, false
		}
		return Color{R: r, G: g, B: b, A: 1.0}, true
	}
	if strings.HasPrefix(s, "rgba(") && strings.HasSuffix(s, ")") {
		inner := s[5 : len(s)-1]
		parts := strings.Split(inner, ",")
		if len(parts) != 4 {
			return Color{}, false
		}
		r, ok1 := parseColorComponent(parts[0])
		g, ok2 := parseColorComponent(parts[1])
		b, ok3 := parseColorComponent(parts[2])
		a, err := strconv.ParseFloat(strings.TrimSpace(parts[3]), 64)
		if !ok1 || !ok2 || !ok3 || err != nil || math.IsNaN(a) || math.IsInf(a, 0) {
			return Color{}, false
		}
		return Color{R: r, G: g, B: b, A: clamp01(a)}, true
	}

	switch s {
	case "transparent":
		return Color{0, 0, 0, 0}, true
	case "black":
		return Color{0, 0, 0, 1}, true
	case "white":
		return Color{1, 1, 1, 1}, true
	case "red":
		return Color{1, 0, 0, 1}, true
	case "green":
		return Color{0, 128.0 / 255.0, 0, 1}, true
	case "lime":
		return Color{0, 1, 0, 1}, true
	case "blue":
		return Color{0, 0, 1, 1}, true
	case "yellow":
		return Color{1, 1, 0, 1}, true
	case "cyan", "aqua":
		return Color{0, 1, 1, 1}, true
	case "magenta", "fuchsia":
		return Color{1, 0, 1, 1}, true
	case "gray", "grey":
		return Color{128.0 / 255.0, 128.0 / 255.0, 128.0 / 255.0, 1}, true
	case "silver":
		return Color{192.0 / 255.0, 192.0 / 255.0, 192.0 / 255.0, 1}, true
	case "maroon":
		return Color{128.0 / 255.0, 0, 0, 1}, true
	case "olive":
		return Color{128.0 / 255.0, 128.0 / 255.0, 0, 1}, true
	case "navy":
		return Color{0, 0, 128.0 / 255.0, 1}, true
	case "purple":
		return Color{128.0 / 255.0, 0, 128.0 / 255.0, 1}, true
	case "teal":
		return Color{0, 128.0 / 255.0, 128.0 / 255.0, 1}, true
	case "orange":
		return Color{1, 165.0 / 255.0, 0, 1}, true
	case "pink":
		return Color{1, 192.0 / 255.0, 203.0 / 255.0, 1}, true
	case "brown":
		return Color{165.0 / 255.0, 42.0 / 255.0, 42.0 / 255.0, 1}, true
	default:
		return Color{}, false
	}
}

func parseHexDigit(b byte) (int, bool) {
	switch {
	case b >= '0' && b <= '9':
		return int(b - '0'), true
	case b >= 'a' && b <= 'f':
		return int(b-'a') + 10, true
	case b >= 'A' && b <= 'F':
		return int(b-'A') + 10, true
	default:
		return 0, false
	}
}

func parseHexByte(s string) (int, bool) {
	hi, ok1 := parseHexDigit(s[0])
	lo, ok2 := parseHexDigit(s[1])
	if !ok1 || !ok2 {
		return 0, false
	}
	return hi*16 + lo, true
}

func parseColorComponent(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, "%") {
		v, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return clamp01(v / 100.0), true
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return clamp01(v / 255.0), true
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func parsePaint(raw string) (Paint, error) {
	s := strings.TrimSpace(raw)
	ls := strings.ToLower(s)
	if ls == "none" {
		return Paint{Kind: PaintNone}, nil
	}
	if strings.HasPrefix(ls, "url(") && strings.HasSuffix(s, ")") {
		inner := strings.TrimSpace(s[4 : len(s)-1])
		inner = strings.Trim(inner, `"'`)
		if !strings.HasPrefix(inner, "#") || len(inner) < 2 {
			return Paint{}, fmt.Errorf("invalid url paint %q", raw)
		}
		return Paint{Kind: PaintGradient, GradientID: inner[1:]}, nil
	}
	col, ok := ParseColor(s)
	if !ok {
		return Paint{}, fmt.Errorf("invalid color %q", raw)
	}
	return Paint{Kind: PaintColor, Color: col}, nil
}

func parseLength(s string) (val float64, isPct bool, err error) {
	t := strings.TrimSpace(s)
	if t == "" {
		return 0, false, errors.New("empty length")
	}
	if strings.HasSuffix(t, "%") {
		v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(t, "%")), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false, fmt.Errorf("invalid percentage %q", s)
		}
		return v / 100.0, true, nil
	}
	for _, suf := range []string{"px", "pt", "pc", "mm", "cm", "in"} {
		if strings.HasSuffix(strings.ToLower(t), suf) {
			numStr := strings.TrimSpace(t[:len(t)-len(suf)])
			v, err := strconv.ParseFloat(numStr, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return 0, false, fmt.Errorf("invalid length %q", s)
			}
			switch suf {
			case "pt":
				v *= 96.0 / 72.0
			case "pc":
				v *= 16.0
			case "in":
				v *= 96.0
			case "cm":
				v *= 96.0 / 2.54
			case "mm":
				v *= 96.0 / 25.4
			}
			return v, false, nil
		}
	}
	v, err := strconv.ParseFloat(t, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false, fmt.Errorf("invalid number %q", s)
	}
	return v, false, nil
}

// ParseSVG parses an SVG XML document into a Document using #17 xmlx.
func ParseSVG(xmlBytes []byte) (*Document, error) {
	br := coreio.NewBufReader(bytes.NewReader(xmlBytes))
	parser := xmlx.NewPullParser(br, xmlx.Options{})

	doc := &Document{
		Gradients: mapx.NewStringMap[*LinearGradient](),
	}
	var stack []groupState
	var curGrad *LinearGradient
	seenSVG := false

	for {
		ev, eof, err := parser.NextEvent()
		if err != nil {
			return nil, fmt.Errorf("xml parse error: %w", err)
		}
		if eof {
			break
		}
		switch ev.Kind {
		case xmlx.EventStart:
			local := strings.ToLower(ev.Local)
			if !seenSVG {
				if local != "svg" {
					return nil, fmt.Errorf("expected <svg> root element, got <%s>", ev.Local)
				}
				seenSVG = true
				if err := parseSVGRootAttrs(ev.Attrs, doc); err != nil {
					return nil, err
				}
				st := groupState{transform: IdentityMatrix(), style: defaultStyle()}
				if err := applyStyleAndTransform(ev.Attrs, &st, true); err != nil {
					return nil, err
				}
				stack = append(stack, st)
				continue
			}

			parent := stack[len(stack)-1]
			st := groupState{
				transform: parent.transform,
				style:     parent.style,
				inDefs:    parent.inDefs || local == "defs",
			}
			// Opacity is per-element/group multiplier in SVG; inherit non-opacity presentation attrs.
			st.style.Opacity = 1.0
			if err := applyStyleAndTransform(ev.Attrs, &st, false); err != nil {
				return nil, err
			}
			// Multiply parent group opacity cleanly if parent had opacity < 1.
			st.style.Opacity *= parent.style.Opacity

			switch local {
			case "g", "defs":
				stack = append(stack, st)
			case "lineargradient":
				grad, err := parseLinearGradient(ev.Attrs)
				if err != nil {
					return nil, err
				}
				curGrad = grad
				stack = append(stack, st)
			case "stop":
				if curGrad != nil {
					stop, err := parseGradStop(ev.Attrs)
					if err != nil {
						return nil, err
					}
					curGrad.Stops = append(curGrad.Stops, stop)
				}
				stack = append(stack, st)
			case "path":
				dAttr, _ := findAttr(ev.Attrs, "d")
				subs, err := parsePathD(dAttr)
				if err != nil {
					return nil, err
				}
				if !st.inDefs {
					doc.Shapes = append(doc.Shapes, Shape{
						IsPath:    true,
						Subpaths:  subs,
						Transform: st.transform,
						Style:     st.style,
					})
					doc.PathsCount++
				}
				stack = append(stack, st)
			case "rect":
				subs, err := parseRectShape(ev.Attrs)
				if err != nil {
					return nil, err
				}
				if !st.inDefs && len(subs) > 0 {
					doc.Shapes = append(doc.Shapes, Shape{Subpaths: subs, Transform: st.transform, Style: st.style})
				}
				stack = append(stack, st)
			case "circle":
				subs, err := parseCircleShape(ev.Attrs)
				if err != nil {
					return nil, err
				}
				if !st.inDefs && len(subs) > 0 {
					doc.Shapes = append(doc.Shapes, Shape{Subpaths: subs, Transform: st.transform, Style: st.style})
				}
				stack = append(stack, st)
			case "ellipse":
				subs, err := parseEllipseShape(ev.Attrs)
				if err != nil {
					return nil, err
				}
				if !st.inDefs && len(subs) > 0 {
					doc.Shapes = append(doc.Shapes, Shape{Subpaths: subs, Transform: st.transform, Style: st.style})
				}
				stack = append(stack, st)
			case "line":
				subs, err := parseLineShape(ev.Attrs)
				if err != nil {
					return nil, err
				}
				if !st.inDefs && len(subs) > 0 {
					doc.Shapes = append(doc.Shapes, Shape{Subpaths: subs, Transform: st.transform, Style: st.style})
				}
				stack = append(stack, st)
			case "polyline":
				subs, err := parsePolyShape(ev.Attrs, false)
				if err != nil {
					return nil, err
				}
				if !st.inDefs && len(subs) > 0 {
					doc.Shapes = append(doc.Shapes, Shape{Subpaths: subs, Transform: st.transform, Style: st.style})
				}
				stack = append(stack, st)
			case "polygon":
				subs, err := parsePolyShape(ev.Attrs, true)
				if err != nil {
					return nil, err
				}
				if !st.inDefs && len(subs) > 0 {
					doc.Shapes = append(doc.Shapes, Shape{Subpaths: subs, Transform: st.transform, Style: st.style})
				}
				stack = append(stack, st)
			default:
				stack = append(stack, st)
			}

		case xmlx.EventEnd:
			local := strings.ToLower(ev.Local)
			if local == "lineargradient" && curGrad != nil {
				if curGrad.ID != "" {
					doc.Gradients.Put(curGrad.ID, curGrad)
				}
				curGrad = nil
			}
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}

	if !seenSVG {
		return nil, errors.New("missing <svg> root element")
	}
	if !doc.HasWidth {
		if doc.HasViewBox && doc.ViewBox[2] > 0 {
			doc.Width = doc.ViewBox[2]
		} else {
			doc.Width = 300
		}
	}
	if !doc.HasHeight {
		if doc.HasViewBox && doc.ViewBox[3] > 0 {
			doc.Height = doc.ViewBox[3]
		} else {
			doc.Height = 150
		}
	}
	return doc, nil
}

func findAttr(attrs []xmlx.Attr, name string) (string, bool) {
	for _, a := range attrs {
		if strings.EqualFold(a.Local, name) || strings.EqualFold(a.QName, name) {
			return a.Value, true
		}
	}
	return "", false
}

func parseSVGRootAttrs(attrs []xmlx.Attr, doc *Document) error {
	if wStr, ok := findAttr(attrs, "width"); ok {
		v, pct, err := parseLength(wStr)
		if err != nil || pct || v <= 0 {
			return fmt.Errorf("invalid svg width %q", wStr)
		}
		doc.Width = v
		doc.HasWidth = true
	}
	if hStr, ok := findAttr(attrs, "height"); ok {
		v, pct, err := parseLength(hStr)
		if err != nil || pct || v <= 0 {
			return fmt.Errorf("invalid svg height %q", hStr)
		}
		doc.Height = v
		doc.HasHeight = true
	}
	if vbStr, ok := findAttr(attrs, "viewBox"); ok {
		nums, err := parseFloatList(vbStr)
		if err != nil || len(nums) != 4 || nums[2] <= 0 || nums[3] <= 0 {
			return fmt.Errorf("invalid viewBox %q", vbStr)
		}
		doc.HasViewBox = true
		doc.ViewBox = [4]float64{nums[0], nums[1], nums[2], nums[3]}
	}
	return nil
}

func applyStyleAndTransform(attrs []xmlx.Attr, st *groupState, isRoot bool) error {
	if !isRoot {
		if tr, ok := findAttr(attrs, "transform"); ok {
			m, err := parseTransformList(tr)
			if err != nil {
				return err
			}
			st.transform = st.transform.Mul(m)
		}
	}
	for _, a := range attrs {
		k := strings.ToLower(a.Local)
		if k == "" {
			k = strings.ToLower(a.QName)
		}
		v := strings.TrimSpace(a.Value)
		switch k {
		case "style":
			decls := strings.Split(v, ";")
			for _, decl := range decls {
				decl = strings.TrimSpace(decl)
				if decl == "" {
					continue
				}
				colon := strings.IndexByte(decl, ':')
				if colon < 0 {
					continue
				}
				sk := strings.ToLower(strings.TrimSpace(decl[:colon]))
				sv := strings.TrimSpace(decl[colon+1:])
				if err := applySingleStyleAttr(sk, sv, &st.style); err != nil {
					return err
				}
			}
		default:
			if err := applySingleStyleAttr(k, v, &st.style); err != nil {
				return err
			}
		}
	}
	return nil
}

func applySingleStyleAttr(k, v string, style *ShapeStyle) error {
	switch k {
	case "fill":
		p, err := parsePaint(v)
		if err != nil {
			return err
		}
		style.Fill = p
	case "fill-rule":
		switch strings.ToLower(v) {
		case "nonzero":
			style.FillRule = FillNonZero
		case "evenodd":
			style.FillRule = FillEvenOdd
		default:
			return fmt.Errorf("invalid fill-rule %q", v)
		}
	case "fill-opacity":
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(f) {
			return fmt.Errorf("invalid fill-opacity %q", v)
		}
		style.FillOpacity = clamp01(f)
	case "stroke":
		p, err := parsePaint(v)
		if err != nil {
			return err
		}
		style.Stroke = p
	case "stroke-width":
		f, pct, err := parseLength(v)
		if err != nil || pct || f < 0 {
			return fmt.Errorf("invalid stroke-width %q", v)
		}
		style.StrokeWidth = f
	case "stroke-linecap":
		switch strings.ToLower(v) {
		case "butt":
			style.StrokeCap = CapButt
		case "round":
			style.StrokeCap = CapRound
		case "square":
			style.StrokeCap = CapSquare
		default:
			return fmt.Errorf("invalid stroke-linecap %q", v)
		}
	case "stroke-linejoin":
		switch strings.ToLower(v) {
		case "miter":
			style.StrokeJoin = JoinMiter
		case "round":
			style.StrokeJoin = JoinRound
		case "bevel":
			style.StrokeJoin = JoinBevel
		default:
			return fmt.Errorf("invalid stroke-linejoin %q", v)
		}
	case "stroke-miterlimit":
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(f) || f < 1 {
			return fmt.Errorf("invalid stroke-miterlimit %q", v)
		}
		style.MiterLimit = f
	case "stroke-opacity":
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(f) {
			return fmt.Errorf("invalid stroke-opacity %q", v)
		}
		style.StrokeOpacity = clamp01(f)
	case "opacity":
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(f) {
			return fmt.Errorf("invalid opacity %q", v)
		}
		style.Opacity = clamp01(f)
	}
	return nil
}

func parseLinearGradient(attrs []xmlx.Attr) (*LinearGradient, error) {
	g := &LinearGradient{
		X1: 0, Y1: 0, X2: 1, Y2: 0,
		Units:     GradObjBBox,
		Transform: IdentityMatrix(),
	}
	if id, ok := findAttr(attrs, "id"); ok {
		g.ID = strings.TrimSpace(id)
	}
	if u, ok := findAttr(attrs, "gradientUnits"); ok {
		switch strings.TrimSpace(u) {
		case "userSpaceOnUse":
			g.Units = GradUserSpace
		case "objectBoundingBox":
			g.Units = GradObjBBox
		default:
			return nil, fmt.Errorf("invalid gradientUnits %q", u)
		}
	}
	if s, ok := findAttr(attrs, "x1"); ok {
		v, pct, err := parseLength(s)
		if err != nil {
			return nil, err
		}
		g.X1, g.HasX1, g.X1Pct = v, true, pct
	}
	if s, ok := findAttr(attrs, "y1"); ok {
		v, pct, err := parseLength(s)
		if err != nil {
			return nil, err
		}
		g.Y1, g.HasY1, g.Y1Pct = v, true, pct
	}
	if s, ok := findAttr(attrs, "x2"); ok {
		v, pct, err := parseLength(s)
		if err != nil {
			return nil, err
		}
		g.X2, g.HasX2, g.X2Pct = v, true, pct
	}
	if s, ok := findAttr(attrs, "y2"); ok {
		v, pct, err := parseLength(s)
		if err != nil {
			return nil, err
		}
		g.Y2, g.HasY2, g.Y2Pct = v, true, pct
	}
	if tr, ok := findAttr(attrs, "gradientTransform"); ok {
		m, err := parseTransformList(tr)
		if err != nil {
			return nil, err
		}
		g.Transform = m
	}
	return g, nil
}

func parseGradStop(attrs []xmlx.Attr) (GradStop, error) {
	var st GradStop
	st.Color = Color{0, 0, 0, 1}
	stopOp := 1.0
	if off, ok := findAttr(attrs, "offset"); ok {
		v, _, err := parseLength(off)
		if err != nil {
			return st, err
		}
		st.Offset = clamp01(v)
	}
	if colStr, ok := findAttr(attrs, "stop-color"); ok {
		c, ok := ParseColor(colStr)
		if !ok {
			return st, fmt.Errorf("invalid stop-color %q", colStr)
		}
		st.Color = c
	}
	if opStr, ok := findAttr(attrs, "stop-opacity"); ok {
		f, err := strconv.ParseFloat(strings.TrimSpace(opStr), 64)
		if err != nil || math.IsNaN(f) {
			return st, fmt.Errorf("invalid stop-opacity %q", opStr)
		}
		stopOp = clamp01(f)
	}
	if styleStr, ok := findAttr(attrs, "style"); ok {
		for _, decl := range strings.Split(styleStr, ";") {
			colon := strings.IndexByte(decl, ':')
			if colon < 0 {
				continue
			}
			sk := strings.ToLower(strings.TrimSpace(decl[:colon]))
			sv := strings.TrimSpace(decl[colon+1:])
			switch sk {
			case "stop-color":
				if c, ok := ParseColor(sv); ok {
					st.Color = c
				}
			case "stop-opacity":
				if f, err := strconv.ParseFloat(sv, 64); err == nil && !math.IsNaN(f) {
					stopOp = clamp01(f)
				}
			}
		}
	}
	st.Color.A *= stopOp
	return st, nil
}

func parseTransformList(s string) (Matrix2D, error) {
	m := IdentityMatrix()
	i := 0
	n := len(s)
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n' || s[i] == ',') {
			i++
		}
		if i >= n {
			break
		}
		nameStart := i
		for i < n && s[i] != '(' && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		name := strings.TrimSpace(s[nameStart:i])
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n || s[i] != '(' {
			return m, fmt.Errorf("invalid transform near %q", s[nameStart:])
		}
		i++ // skip '('
		argStart := i
		for i < n && s[i] != ')' {
			i++
		}
		if i >= n {
			return m, fmt.Errorf("unclosed transform in %q", s)
		}
		argStr := s[argStart:i]
		i++ // skip ')'
		args, err := parseFloatList(argStr)
		if err != nil {
			return m, fmt.Errorf("transform %s: %w", name, err)
		}
		var tm Matrix2D
		switch strings.ToLower(name) {
		case "matrix":
			if len(args) != 6 {
				return m, fmt.Errorf("matrix() expects 6 args, got %d", len(args))
			}
			tm = Matrix2D{A: args[0], B: args[1], C: args[2], D: args[3], E: args[4], F: args[5]}
		case "translate":
			if len(args) == 1 {
				tm = Translate(args[0], 0)
			} else if len(args) == 2 {
				tm = Translate(args[0], args[1])
			} else {
				return m, fmt.Errorf("translate() expects 1 or 2 args")
			}
		case "scale":
			if len(args) == 1 {
				tm = Scale(args[0], args[0])
			} else if len(args) == 2 {
				tm = Scale(args[0], args[1])
			} else {
				return m, fmt.Errorf("scale() expects 1 or 2 args")
			}
		case "rotate":
			if len(args) == 1 {
				tm = Rotate(args[0])
			} else if len(args) == 3 {
				tm = RotateAround(args[0], args[1], args[2])
			} else {
				return m, fmt.Errorf("rotate() expects 1 or 3 args")
			}
		case "skewx":
			if len(args) != 1 {
				return m, fmt.Errorf("skewX() expects 1 arg")
			}
			tm = SkewX(args[0])
		case "skewy":
			if len(args) != 1 {
				return m, fmt.Errorf("skewY() expects 1 arg")
			}
			tm = SkewY(args[0])
		default:
			return m, fmt.Errorf("unsupported transform %q", name)
		}
		m = m.Mul(tm)
	}
	return m, nil
}

func parseFloatList(s string) ([]float64, error) {
	var out []float64
	i := 0
	n := len(s)
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n' || s[i] == ',') {
			i++
		}
		if i >= n {
			break
		}
		v, next, err := readSVGNumber(s, i)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		i = next
	}
	return out, nil
}

func readSVGNumber(s string, pos int) (float64, int, error) {
	n := len(s)
	i := pos
	if i < n && (s[i] == '+' || s[i] == '-') {
		i++
	}
	hasDigit := false
	for i < n && s[i] >= '0' && s[i] <= '9' {
		hasDigit = true
		i++
	}
	if i < n && s[i] == '.' {
		i++
		for i < n && s[i] >= '0' && s[i] <= '9' {
			hasDigit = true
			i++
		}
	}
	if !hasDigit {
		return 0, pos, fmt.Errorf("expected number at %q", s[pos:])
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		expPos := i + 1
		if expPos < n && (s[expPos] == '+' || s[expPos] == '-') {
			expPos++
		}
		expDigits := false
		for expPos < n && s[expPos] >= '0' && s[expPos] <= '9' {
			expDigits = true
			expPos++
		}
		if expDigits {
			i = expPos
		}
	}
	v, err := strconv.ParseFloat(s[pos:i], 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, pos, fmt.Errorf("invalid number %q", s[pos:i])
	}
	return v, i, nil
}

func skipPathSep(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n' || s[i] == ',') {
		i++
	}
	return i
}

func isPathCmd(b byte) bool {
	switch b {
	case 'M', 'm', 'L', 'l', 'H', 'h', 'V', 'v', 'C', 'c', 'S', 's', 'Q', 'q', 'T', 't', 'A', 'a', 'Z', 'z':
		return true
	default:
		return false
	}
}

func parsePathD(d string) ([]Subpath, error) {
	var subs []Subpath
	var cur Subpath
	hasCur := false

	var curX, curY float64
	var startX, startY float64
	var lastCtrlX, lastCtrlY float64
	var lastCmd byte

	flushCur := func(closed bool) {
		if hasCur && len(cur.Points) > 0 {
			cur.Closed = closed
			subs = append(subs, cur)
			cur = Subpath{}
			hasCur = false
		}
	}

	i := 0
	n := len(d)
	var cmd byte
	const flatTol = 0.15

	for {
		i = skipPathSep(d, i)
		if i >= n {
			break
		}
		if isPathCmd(d[i]) {
			cmd = d[i]
			i++
		} else if cmd == 0 {
			return nil, fmt.Errorf("invalid path data starting at %q", d[i:])
		} else if (d[i] >= '0' && d[i] <= '9') || d[i] == '-' || d[i] == '+' || d[i] == '.' {
			// Implicit repeat: after M->L, after m->l.
			if cmd == 'M' {
				cmd = 'L'
			} else if cmd == 'm' {
				cmd = 'l'
			}
		} else {
			return nil, fmt.Errorf("unexpected character %q in path data", d[i])
		}

		readNum := func() (float64, error) {
			i = skipPathSep(d, i)
			if i >= n {
				return 0, errors.New("unexpected end of path data")
			}
			v, next, err := readSVGNumber(d, i)
			if err != nil {
				return 0, err
			}
			i = next
			return v, nil
		}
		readFlag := func() (bool, error) {
			i = skipPathSep(d, i)
			if i >= n {
				return false, errors.New("unexpected end of path data reading arc flag")
			}
			if d[i] == '0' {
				i++
				return false, nil
			}
			if d[i] == '1' {
				i++
				return true, nil
			}
			return false, fmt.Errorf("invalid arc flag %q", d[i])
		}

		switch cmd {
		case 'M', 'm':
			x, err := readNum()
			if err != nil {
				return nil, err
			}
			y, err := readNum()
			if err != nil {
				return nil, err
			}
			flushCur(false)
			if cmd == 'm' && (hasCur || len(subs) > 0 || lastCmd != 0) {
				x += curX
				y += curY
			}
			curX, curY = x, y
			startX, startY = x, y
			cur = Subpath{Points: []Vec2{{x, y}}}
			hasCur = true
			lastCmd = cmd

		case 'L', 'l':
			x, err := readNum()
			if err != nil {
				return nil, err
			}
			y, err := readNum()
			if err != nil {
				return nil, err
			}
			if cmd == 'l' {
				x += curX
				y += curY
			}
			if !hasCur {
				cur = Subpath{Points: []Vec2{{curX, curY}}}
				hasCur = true
			}
			cur.Points = append(cur.Points, Vec2{x, y})
			curX, curY = x, y
			lastCmd = cmd

		case 'H', 'h':
			x, err := readNum()
			if err != nil {
				return nil, err
			}
			if cmd == 'h' {
				x += curX
			}
			if !hasCur {
				cur = Subpath{Points: []Vec2{{curX, curY}}}
				hasCur = true
			}
			cur.Points = append(cur.Points, Vec2{x, curY})
			curX = x
			lastCmd = cmd

		case 'V', 'v':
			y, err := readNum()
			if err != nil {
				return nil, err
			}
			if cmd == 'v' {
				y += curY
			}
			if !hasCur {
				cur = Subpath{Points: []Vec2{{curX, curY}}}
				hasCur = true
			}
			cur.Points = append(cur.Points, Vec2{curX, y})
			curY = y
			lastCmd = cmd

		case 'C', 'c':
			x1, err := readNum()
			if err != nil {
				return nil, err
			}
			y1, err := readNum()
			if err != nil {
				return nil, err
			}
			x2, err := readNum()
			if err != nil {
				return nil, err
			}
			y2, err := readNum()
			if err != nil {
				return nil, err
			}
			x, err := readNum()
			if err != nil {
				return nil, err
			}
			y, err := readNum()
			if err != nil {
				return nil, err
			}
			if cmd == 'c' {
				x1 += curX
				y1 += curY
				x2 += curX
				y2 += curY
				x += curX
				y += curY
			}
			if !hasCur {
				cur = Subpath{Points: []Vec2{{curX, curY}}}
				hasCur = true
			}
			flattenCubic(Vec2{curX, curY}, Vec2{x1, y1}, Vec2{x2, y2}, Vec2{x, y}, flatTol, &cur.Points, 0)
			lastCtrlX, lastCtrlY = x2, y2
			curX, curY = x, y
			lastCmd = cmd

		case 'S', 's':
			x2, err := readNum()
			if err != nil {
				return nil, err
			}
			y2, err := readNum()
			if err != nil {
				return nil, err
			}
			x, err := readNum()
			if err != nil {
				return nil, err
			}
			y, err := readNum()
			if err != nil {
				return nil, err
			}
			if cmd == 's' {
				x2 += curX
				y2 += curY
				x += curX
				y += curY
			}
			x1, y1 := curX, curY
			if lastCmd == 'C' || lastCmd == 'c' || lastCmd == 'S' || lastCmd == 's' {
				x1 = 2*curX - lastCtrlX
				y1 = 2*curY - lastCtrlY
			}
			if !hasCur {
				cur = Subpath{Points: []Vec2{{curX, curY}}}
				hasCur = true
			}
			flattenCubic(Vec2{curX, curY}, Vec2{x1, y1}, Vec2{x2, y2}, Vec2{x, y}, flatTol, &cur.Points, 0)
			lastCtrlX, lastCtrlY = x2, y2
			curX, curY = x, y
			lastCmd = cmd

		case 'Q', 'q':
			qx, err := readNum()
			if err != nil {
				return nil, err
			}
			qy, err := readNum()
			if err != nil {
				return nil, err
			}
			x, err := readNum()
			if err != nil {
				return nil, err
			}
			y, err := readNum()
			if err != nil {
				return nil, err
			}
			if cmd == 'q' {
				qx += curX
				qy += curY
				x += curX
				y += curY
			}
			if !hasCur {
				cur = Subpath{Points: []Vec2{{curX, curY}}}
				hasCur = true
			}
			flattenQuad(Vec2{curX, curY}, Vec2{qx, qy}, Vec2{x, y}, flatTol, &cur.Points, 0)
			lastCtrlX, lastCtrlY = qx, qy
			curX, curY = x, y
			lastCmd = cmd

		case 'T', 't':
			x, err := readNum()
			if err != nil {
				return nil, err
			}
			y, err := readNum()
			if err != nil {
				return nil, err
			}
			if cmd == 't' {
				x += curX
				y += curY
			}
			qx, qy := curX, curY
			if lastCmd == 'Q' || lastCmd == 'q' || lastCmd == 'T' || lastCmd == 't' {
				qx = 2*curX - lastCtrlX
				qy = 2*curY - lastCtrlY
			}
			if !hasCur {
				cur = Subpath{Points: []Vec2{{curX, curY}}}
				hasCur = true
			}
			flattenQuad(Vec2{curX, curY}, Vec2{qx, qy}, Vec2{x, y}, flatTol, &cur.Points, 0)
			lastCtrlX, lastCtrlY = qx, qy
			curX, curY = x, y
			lastCmd = cmd

		case 'A', 'a':
			rx, err := readNum()
			if err != nil {
				return nil, err
			}
			ry, err := readNum()
			if err != nil {
				return nil, err
			}
			rotDeg, err := readNum()
			if err != nil {
				return nil, err
			}
			largeArc, err := readFlag()
			if err != nil {
				return nil, err
			}
			sweep, err := readFlag()
			if err != nil {
				return nil, err
			}
			x, err := readNum()
			if err != nil {
				return nil, err
			}
			y, err := readNum()
			if err != nil {
				return nil, err
			}
			if cmd == 'a' {
				x += curX
				y += curY
			}
			if !hasCur {
				cur = Subpath{Points: []Vec2{{curX, curY}}}
				hasCur = true
			}
			flattenArc(curX, curY, rx, ry, rotDeg, largeArc, sweep, x, y, flatTol, &cur.Points)
			curX, curY = x, y
			lastCmd = cmd

		case 'Z', 'z':
			flushCur(true)
			curX, curY = startX, startY
			lastCmd = cmd
		}
	}
	flushCur(false)
	return subs, nil
}

func pointLineDist(p, a, b Vec2) float64 {
	dx := b.X - a.X
	dy := b.Y - a.Y
	len2 := dx*dx + dy*dy
	if len2 < 1e-12 {
		return math.Hypot(p.X-a.X, p.Y-a.Y)
	}
	cross := math.Abs((p.X-a.X)*dy - (p.Y-a.Y)*dx)
	return cross / math.Sqrt(len2)
}

func flattenCubic(p0, p1, p2, p3 Vec2, tol float64, out *[]Vec2, depth int) {
	if depth >= 12 || (pointLineDist(p1, p0, p3) <= tol && pointLineDist(p2, p0, p3) <= tol) {
		*out = append(*out, p3)
		return
	}
	mid := func(a, b Vec2) Vec2 { return Vec2{(a.X + b.X) * 0.5, (a.Y + b.Y) * 0.5} }
	p01 := mid(p0, p1)
	p12 := mid(p1, p2)
	p23 := mid(p2, p3)
	p012 := mid(p01, p12)
	p123 := mid(p12, p23)
	p0123 := mid(p012, p123)
	flattenCubic(p0, p01, p012, p0123, tol, out, depth+1)
	flattenCubic(p0123, p123, p23, p3, tol, out, depth+1)
}

func flattenQuad(p0, p1, p2 Vec2, tol float64, out *[]Vec2, depth int) {
	if depth >= 12 || pointLineDist(p1, p0, p2) <= tol {
		*out = append(*out, p2)
		return
	}
	mid := func(a, b Vec2) Vec2 { return Vec2{(a.X + b.X) * 0.5, (a.Y + b.Y) * 0.5} }
	p01 := mid(p0, p1)
	p12 := mid(p1, p2)
	p012 := mid(p01, p12)
	flattenQuad(p0, p01, p012, tol, out, depth+1)
	flattenQuad(p012, p12, p2, tol, out, depth+1)
}

func flattenArc(x1, y1, rx, ry, phiDeg float64, largeArc, sweep bool, x2, y2, tol float64, out *[]Vec2) {
	if x1 == x2 && y1 == y2 {
		return
	}
	rx = math.Abs(rx)
	ry = math.Abs(ry)
	if rx < 1e-9 || ry < 1e-9 {
		*out = append(*out, Vec2{x2, y2})
		return
	}
	phi := phiDeg * math.Pi / 180.0
	cp, sp := math.Cos(phi), math.Sin(phi)
	dx2 := (x1 - x2) * 0.5
	dy2 := (y1 - y2) * 0.5
	x1p := cp*dx2 + sp*dy2
	y1p := -sp*dx2 + cp*dy2

	rx2 := rx * rx
	ry2 := ry * ry
	x1p2 := x1p * x1p
	y1p2 := y1p * y1p
	lam := x1p2/rx2 + y1p2/ry2
	if lam > 1.0 {
		s := math.Sqrt(lam)
		rx *= s
		ry *= s
		rx2 = rx * rx
		ry2 = ry * ry
	}

	num := math.Max(0, rx2*ry2-rx2*y1p2-ry2*x1p2)
	den := rx2*y1p2 + ry2*x1p2
	factor := 0.0
	if den > 1e-12 {
		factor = math.Sqrt(num / den)
	}
	if largeArc == sweep {
		factor = -factor
	}
	cxp := factor * (rx * y1p / ry)
	cyp := factor * (-ry * x1p / rx)
	cx := cp*cxp - sp*cyp + (x1+x2)*0.5
	cy := sp*cxp + cp*cyp + (y1+y2)*0.5

	vecAngle := func(ux, uy, vx, vy float64) float64 {
		dot := ux*vx + uy*vy
		lenProd := math.Hypot(ux, uy) * math.Hypot(vx, vy)
		if lenProd < 1e-12 {
			return 0
		}
		c := dot / lenProd
		if c < -1 {
			c = -1
		} else if c > 1 {
			c = 1
		}
		ang := math.Acos(c)
		if ux*vy-uy*vx < 0 {
			ang = -ang
		}
		return ang
	}

	ux, uy := (x1p-cxp)/rx, (y1p-cyp)/ry
	vx, vy := (-x1p-cxp)/rx, (-y1p-cyp)/ry
	theta1 := vecAngle(1, 0, ux, uy)
	dTheta := vecAngle(ux, uy, vx, vy)
	if !sweep && dTheta > 0 {
		dTheta -= 2 * math.Pi
	} else if sweep && dTheta < 0 {
		dTheta += 2 * math.Pi
	}

	segs := int(math.Ceil(math.Abs(dTheta) / (math.Pi / 12.0)))
	if segs < 1 {
		segs = 1
	}
	_ = tol
	for k := 1; k <= segs; k++ {
		t := theta1 + dTheta*float64(k)/float64(segs)
		px := rx * math.Cos(t)
		py := ry * math.Sin(t)
		*out = append(*out, Vec2{
			X: cp*px - sp*py + cx,
			Y: sp*px + cp*py + cy,
		})
	}
}

func attrFloat(attrs []xmlx.Attr, name string, def float64) (float64, error) {
	s, ok := findAttr(attrs, name)
	if !ok {
		return def, nil
	}
	v, _, err := parseLength(s)
	return v, err
}

func parseRectShape(attrs []xmlx.Attr) ([]Subpath, error) {
	x, err := attrFloat(attrs, "x", 0)
	if err != nil {
		return nil, err
	}
	y, err := attrFloat(attrs, "y", 0)
	if err != nil {
		return nil, err
	}
	w, err := attrFloat(attrs, "width", 0)
	if err != nil {
		return nil, err
	}
	h, err := attrFloat(attrs, "height", 0)
	if err != nil {
		return nil, err
	}
	if w <= 0 || h <= 0 {
		return nil, nil
	}
	rx, err := attrFloat(attrs, "rx", -1)
	if err != nil {
		return nil, err
	}
	ry, err := attrFloat(attrs, "ry", -1)
	if err != nil {
		return nil, err
	}
	if rx < 0 && ry >= 0 {
		rx = ry
	}
	if ry < 0 && rx >= 0 {
		ry = rx
	}
	if rx <= 0 || ry <= 0 {
		return []Subpath{{
			Points: []Vec2{{x, y}, {x + w, y}, {x + w, y + h}, {x, y + h}},
			Closed: true,
		}}, nil
	}
	if rx > w*0.5 {
		rx = w * 0.5
	}
	if ry > h*0.5 {
		ry = h * 0.5
	}
	const k = 0.5522847498307936
	kx, ky := rx*k, ry*k
	pts := []Vec2{{x + rx, y}, {x + w - rx, y}}
	flattenCubic(Vec2{x + w - rx, y}, Vec2{x + w - rx + kx, y}, Vec2{x + w, y + ry - ky}, Vec2{x + w, y + ry}, 0.15, &pts, 0)
	pts = append(pts, Vec2{x + w, y + h - ry})
	flattenCubic(Vec2{x + w, y + h - ry}, Vec2{x + w, y + h - ry + ky}, Vec2{x + w - rx + kx, y + h}, Vec2{x + w - rx, y + h}, 0.15, &pts, 0)
	pts = append(pts, Vec2{x + rx, y + h})
	flattenCubic(Vec2{x + rx, y + h}, Vec2{x + rx - kx, y + h}, Vec2{x, y + h - ry + ky}, Vec2{x, y + h - ry}, 0.15, &pts, 0)
	pts = append(pts, Vec2{x, y + ry})
	flattenCubic(Vec2{x, y + ry}, Vec2{x, y + ry - ky}, Vec2{x + rx - kx, y}, Vec2{x + rx, y}, 0.15, &pts, 0)
	return []Subpath{{Points: pts, Closed: true}}, nil
}

func parseCircleShape(attrs []xmlx.Attr) ([]Subpath, error) {
	cx, err := attrFloat(attrs, "cx", 0)
	if err != nil {
		return nil, err
	}
	cy, err := attrFloat(attrs, "cy", 0)
	if err != nil {
		return nil, err
	}
	r, err := attrFloat(attrs, "r", 0)
	if err != nil {
		return nil, err
	}
	if r <= 0 {
		return nil, nil
	}
	return ellipseSubpaths(cx, cy, r, r), nil
}

func parseEllipseShape(attrs []xmlx.Attr) ([]Subpath, error) {
	cx, err := attrFloat(attrs, "cx", 0)
	if err != nil {
		return nil, err
	}
	cy, err := attrFloat(attrs, "cy", 0)
	if err != nil {
		return nil, err
	}
	rx, err := attrFloat(attrs, "rx", 0)
	if err != nil {
		return nil, err
	}
	ry, err := attrFloat(attrs, "ry", 0)
	if err != nil {
		return nil, err
	}
	if rx <= 0 || ry <= 0 {
		return nil, nil
	}
	return ellipseSubpaths(cx, cy, rx, ry), nil
}

func ellipseSubpaths(cx, cy, rx, ry float64) []Subpath {
	const k = 0.5522847498307936
	kx, ky := rx*k, ry*k
	pts := []Vec2{{cx + rx, cy}}
	flattenCubic(Vec2{cx + rx, cy}, Vec2{cx + rx, cy + ky}, Vec2{cx + kx, cy + ry}, Vec2{cx, cy + ry}, 0.1, &pts, 0)
	flattenCubic(Vec2{cx, cy + ry}, Vec2{cx - kx, cy + ry}, Vec2{cx - rx, cy + ky}, Vec2{cx - rx, cy}, 0.1, &pts, 0)
	flattenCubic(Vec2{cx - rx, cy}, Vec2{cx - rx, cy - ky}, Vec2{cx - kx, cy - ry}, Vec2{cx, cy - ry}, 0.1, &pts, 0)
	flattenCubic(Vec2{cx, cy - ry}, Vec2{cx + kx, cy - ry}, Vec2{cx + rx, cy - ky}, Vec2{cx + rx, cy}, 0.1, &pts, 0)
	return []Subpath{{Points: pts, Closed: true}}
}

func parseLineShape(attrs []xmlx.Attr) ([]Subpath, error) {
	x1, err := attrFloat(attrs, "x1", 0)
	if err != nil {
		return nil, err
	}
	y1, err := attrFloat(attrs, "y1", 0)
	if err != nil {
		return nil, err
	}
	x2, err := attrFloat(attrs, "x2", 0)
	if err != nil {
		return nil, err
	}
	y2, err := attrFloat(attrs, "y2", 0)
	if err != nil {
		return nil, err
	}
	return []Subpath{{Points: []Vec2{{x1, y1}, {x2, y2}}, Closed: false}}, nil
}

func parsePolyShape(attrs []xmlx.Attr, closed bool) ([]Subpath, error) {
	ptsStr, ok := findAttr(attrs, "points")
	if !ok {
		return nil, nil
	}
	nums, err := parseFloatList(ptsStr)
	if err != nil {
		return nil, err
	}
	if len(nums) < 4 {
		return nil, nil
	}
	pts := make([]Vec2, 0, len(nums)/2)
	for i := 0; i+1 < len(nums); i += 2 {
		pts = append(pts, Vec2{nums[i], nums[i+1]})
	}
	return []Subpath{{Points: pts, Closed: closed}}, nil
}
