package phys2dx

import (
	"errors"
	"math"
)

// Vec2 is a stack-allocated 2D vector.
type Vec2 struct {
	X, Y float64
}

func (v Vec2) Add(o Vec2) Vec2    { return Vec2{v.X + o.X, v.Y + o.Y} }
func (v Vec2) Sub(o Vec2) Vec2    { return Vec2{v.X - o.X, v.Y - o.Y} }
func (v Vec2) Mul(s float64) Vec2 { return Vec2{v.X * s, v.Y * s} }
func (v Vec2) Dot(o Vec2) float64 { return v.X*o.X + v.Y*o.Y }
func (v Vec2) Cross(o Vec2) float64 {
	return v.X*o.Y - v.Y*o.X
}
func (v Vec2) LenSq() float64 { return v.X*v.X + v.Y*v.Y }
func (v Vec2) Len() float64   { return math.Sqrt(v.LenSq()) }
func (v Vec2) Perp() Vec2     { return Vec2{-v.Y, v.X} }
func (v Vec2) Rotate(angle float64) Vec2 {
	c := math.Cos(angle)
	s := math.Sin(angle)
	return Vec2{v.X*c - v.Y*s, v.X*s + v.Y*c}
}

func crossScalarVec(s float64, v Vec2) Vec2 {
	return Vec2{-s * v.Y, s * v.X}
}

// ShapeKind identifies rigid-body collision geometry.
type ShapeKind uint8

const (
	ShapeCircle ShapeKind = iota
	ShapePolygon
)

// AABB is a 2D axis-aligned bounding box.
type AABB struct {
	MinX, MinY float64
	MaxX, MaxY float64
}

// Body represents a 2D rigid body.
type Body struct {
	ID          int
	Static      bool
	Shape       ShapeKind
	Radius      float64
	LocalVerts  []Vec2 // CCW convex polygon in local coordinates
	LocalNorms  []Vec2 // outward edge normals in local coordinates
	WorldVerts  []Vec2 // cached world vertices
	WorldNorms  []Vec2 // cached world normals
	Pos         Vec2
	Angle       float64
	Vel         Vec2
	AngVel      float64
	Mass        float64
	InvMass     float64
	Inertia     float64
	InvInertia  float64
	Friction    float64
	Restitution float64
	BoxW, BoxH  float64
	IsBox       bool
}

// JointKind identifies distance vs revolute joints.
type JointKind uint8

const (
	JointDistance JointKind = iota
	JointRevolute
)

// Joint constrains two bodies.
type Joint struct {
	Kind    JointKind
	BodyA   int // body ID
	BodyB   int // body ID
	AnchorA Vec2
	AnchorB Vec2
	Length  float64
}

// ContactPoint is one clipped contact inside a manifold.
type ContactPoint struct {
	Pos    Vec2
	Pen    float64
	JnAcc  float64
	JtAcc  float64
	FeatID uint64
}

// Manifold holds up to 2 contacts between BodyIdxA and BodyIdxB.
type Manifold struct {
	IdxA   int
	IdxB   int
	IDA    int
	IDB    int
	Normal Vec2 // from A to B
	Points [2]ContactPoint
	Count  int
}

func validateConvexCCW(verts []Vec2) error {
	if len(verts) < 3 {
		return errors.New("polygon must have >= 3 vertices")
	}
	area2 := 0.0
	for i := 0; i < len(verts); i++ {
		a := verts[i]
		b := verts[(i+1)%len(verts)]
		area2 += a.Cross(b)
	}
	if area2 <= 1e-9 {
		return errors.New("polygon must be non-degenerate CCW")
	}
	for i := 0; i < len(verts); i++ {
		a := verts[i]
		b := verts[(i+1)%len(verts)]
		c := verts[(i+2)%len(verts)]
		ab := b.Sub(a)
		bc := c.Sub(b)
		if ab.Cross(bc) < -1e-7 {
			return errors.New("polygon is not convex")
		}
	}
	return nil
}

func polygonInertia(verts []Vec2, mass float64) float64 {
	var num, den float64
	for i := 0; i < len(verts); i++ {
		p0 := verts[i]
		p1 := verts[(i+1)%len(verts)]
		cr := math.Abs(p0.Cross(p1))
		num += cr * (p0.Dot(p0) + p0.Dot(p1) + p1.Dot(p1))
		den += cr
	}
	if den < 1e-12 {
		return mass
	}
	return (mass / 6.0) * (num / den)
}

func computeEdgeNormals(verts []Vec2) []Vec2 {
	norms := make([]Vec2, len(verts))
	for i := 0; i < len(verts); i++ {
		a := verts[i]
		b := verts[(i+1)%len(verts)]
		edge := b.Sub(a)
		n := Vec2{edge.Y, -edge.X} // outward normal for CCW
		l := n.Len()
		if l > 1e-12 {
			n = n.Mul(1.0 / l)
		}
		norms[i] = n
	}
	return norms
}

func (b *Body) syncWorldGeom() AABB {
	if b.Shape == ShapeCircle {
		return AABB{
			MinX: b.Pos.X - b.Radius,
			MinY: b.Pos.Y - b.Radius,
			MaxX: b.Pos.X + b.Radius,
			MaxY: b.Pos.Y + b.Radius,
		}
	}
	c := math.Cos(b.Angle)
	s := math.Sin(b.Angle)
	if len(b.WorldVerts) != len(b.LocalVerts) {
		b.WorldVerts = make([]Vec2, len(b.LocalVerts))
		b.WorldNorms = make([]Vec2, len(b.LocalNorms))
	}
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for i, lv := range b.LocalVerts {
		wx := b.Pos.X + lv.X*c - lv.Y*s
		wy := b.Pos.Y + lv.X*s + lv.Y*c
		b.WorldVerts[i] = Vec2{wx, wy}
		ln := b.LocalNorms[i]
		b.WorldNorms[i] = Vec2{ln.X*c - ln.Y*s, ln.X*s + ln.Y*c}
		if wx < minX {
			minX = wx
		}
		if wy < minY {
			minY = wy
		}
		if wx > maxX {
			maxX = wx
		}
		if wy > maxY {
			maxY = wy
		}
	}
	return AABB{MinX: minX, MinY: minY, MaxX: maxX, MaxY: maxY}
}

// CollideSAT computes narrow-phase contact manifold between rigid bodies a and b.
func CollideSAT(a, b *Body, idxA, idxB int) (Manifold, bool) {
	if a.Shape == ShapeCircle && b.Shape == ShapeCircle {
		return collideCircleCircle(a, b, idxA, idxB)
	}
	if a.Shape == ShapeCircle && b.Shape == ShapePolygon {
		return collideCirclePoly(a, b, idxA, idxB)
	}
	if a.Shape == ShapePolygon && b.Shape == ShapeCircle {
		m, ok := collideCirclePoly(b, a, idxB, idxA)
		if !ok {
			return Manifold{}, false
		}
		m.IdxA, m.IdxB = idxA, idxB
		m.IDA, m.IDB = a.ID, b.ID
		m.Normal = m.Normal.Mul(-1)
		return m, true
	}
	return collidePolyPoly(a, b, idxA, idxB)
}

func collideCircleCircle(a, b *Body, idxA, idxB int) (Manifold, bool) {
	d := b.Pos.Sub(a.Pos)
	rSum := a.Radius + b.Radius
	distSq := d.LenSq()
	if distSq >= rSum*rSum {
		return Manifold{}, false
	}
	dist := math.Sqrt(distSq)
	var n Vec2
	var pen float64
	var cp Vec2
	if dist > 1e-9 {
		n = d.Mul(1.0 / dist)
		pen = rSum - dist
		cp = a.Pos.Add(n.Mul(a.Radius - pen*0.5))
	} else {
		n = Vec2{0, 1}
		pen = rSum
		cp = a.Pos
	}
	return Manifold{
		IdxA: idxA, IdxB: idxB, IDA: a.ID, IDB: b.ID,
		Normal: n,
		Points: [2]ContactPoint{{Pos: cp, Pen: pen, FeatID: 1}},
		Count:  1,
	}, true
}

func collideCirclePoly(cBody, pBody *Body, idxC, idxP int) (Manifold, bool) {
	// Transform circle center into polygon's local space.
	c := math.Cos(-pBody.Angle)
	s := math.Sin(-pBody.Angle)
	rel := cBody.Pos.Sub(pBody.Pos)
	localC := Vec2{rel.X*c - rel.Y*s, rel.X*s + rel.Y*c}

	verts := pBody.LocalVerts
	norms := pBody.LocalNorms

	maxSep := math.Inf(-1)
	faceIdx := 0
	for i := 0; i < len(verts); i++ {
		sep := norms[i].Dot(localC.Sub(verts[i]))
		if sep > cBody.Radius {
			return Manifold{}, false
		}
		if sep > maxSep {
			maxSep = sep
			faceIdx = i
		}
	}

	var localNormal, localPt Vec2
	var pen float64
	v1 := verts[faceIdx]
	v2 := verts[(faceIdx+1)%len(verts)]
	if maxSep < 1e-9 {
		// Center inside polygon: push out along faceIdx normal
		localNormal = norms[faceIdx].Mul(-1) // from circle to polygon
		pen = cBody.Radius - maxSep
		localPt = localC.Add(localNormal.Mul(cBody.Radius))
	} else {
		// Voronoi region check on edge v1 -> v2
		edge := v2.Sub(v1)
		dot1 := localC.Sub(v1).Dot(edge)
		dot2 := localC.Sub(v2).Dot(edge.Mul(-1))
		if dot1 <= 0 {
			d := localC.Sub(v1)
			distSq := d.LenSq()
			if distSq > cBody.Radius*cBody.Radius {
				return Manifold{}, false
			}
			dist := math.Sqrt(distSq)
			if dist > 1e-9 {
				localNormal = d.Mul(-1.0 / dist)
			} else {
				localNormal = norms[faceIdx].Mul(-1)
			}
			pen = cBody.Radius - dist
			localPt = v1
		} else if dot2 <= 0 {
			d := localC.Sub(v2)
			distSq := d.LenSq()
			if distSq > cBody.Radius*cBody.Radius {
				return Manifold{}, false
			}
			dist := math.Sqrt(distSq)
			if dist > 1e-9 {
				localNormal = d.Mul(-1.0 / dist)
			} else {
				localNormal = norms[faceIdx].Mul(-1)
			}
			pen = cBody.Radius - dist
			localPt = v2
		} else {
			edgeLenSq := edge.LenSq()
			proj := v1.Add(edge.Mul(dot1 / edgeLenSq))
			d := localC.Sub(proj)
			dist := d.Len()
			if dist > cBody.Radius {
				return Manifold{}, false
			}
			localNormal = norms[faceIdx].Mul(-1)
			pen = cBody.Radius - dist
			localPt = proj
		}
	}

	worldN := localNormal.Rotate(pBody.Angle)
	worldPt := pBody.Pos.Add(localPt.Rotate(pBody.Angle))
	return Manifold{
		IdxA: idxC, IdxB: idxP, IDA: cBody.ID, IDB: pBody.ID,
		Normal: worldN,
		Points: [2]ContactPoint{{Pos: worldPt, Pen: pen, FeatID: uint64(faceIdx + 1)}},
		Count:  1,
	}, true
}

func findAxisLeastPenetration(a, b *Body) (bestDist float64, bestFace int) {
	bestDist = math.Inf(-1)
	for i := 0; i < len(a.WorldVerts); i++ {
		n := a.WorldNorms[i]
		vA := a.WorldVerts[i]
		// Support point on b in direction -n
		bestProj := math.Inf(1)
		for _, vB := range b.WorldVerts {
			proj := vB.Sub(vA).Dot(n)
			if proj < bestProj {
				bestProj = proj
			}
		}
		if bestProj > bestDist {
			bestDist = bestProj
			bestFace = i
		}
	}
	return bestDist, bestFace
}

func clipSegmentToLine(in [2]Vec2, normal Vec2, offset float64) ([2]Vec2, int) {
	var out [2]Vec2
	cnt := 0
	d0 := normal.Dot(in[0]) - offset
	d1 := normal.Dot(in[1]) - offset
	if d0 >= 0 {
		out[cnt] = in[0]
		cnt++
	}
	if d1 >= 0 {
		out[cnt] = in[1]
		cnt++
	}
	if d0*d1 < 0 && cnt < 2 {
		alpha := d0 / (d0 - d1)
		out[cnt] = in[0].Add(in[1].Sub(in[0]).Mul(alpha))
		cnt++
	}
	return out, cnt
}

func collidePolyPoly(a, b *Body, idxA, idxB int) (Manifold, bool) {
	penA, faceA := findAxisLeastPenetration(a, b)
	if penA >= 0 {
		return Manifold{}, false
	}
	penB, faceB := findAxisLeastPenetration(b, a)
	if penB >= 0 {
		return Manifold{}, false
	}

	var refBody, incBody *Body
	var refFace int
	flip := false
	const biasRel = 0.95
	const biasAbs = 0.01
	if penA >= penB*biasRel+penA*0.0-biasAbs && penA > penB-biasAbs {
		refBody = a
		incBody = b
		refFace = faceA
	} else {
		refBody = b
		incBody = a
		refFace = faceB
		flip = true
	}

	refNormal := refBody.WorldNorms[refFace]
	v1 := refBody.WorldVerts[refFace]
	v2 := refBody.WorldVerts[(refFace+1)%len(refBody.WorldVerts)]

	// Find most anti-parallel incident face on incBody.
	incFace := 0
	minDot := math.Inf(1)
	for i := 0; i < len(incBody.WorldNorms); i++ {
		d := refNormal.Dot(incBody.WorldNorms[i])
		if d < minDot {
			minDot = d
			incFace = i
		}
	}
	incSeg := [2]Vec2{
		incBody.WorldVerts[incFace],
		incBody.WorldVerts[(incFace+1)%len(incBody.WorldVerts)],
	}

	sideNormal := v2.Sub(v1)
	sideLen := sideNormal.Len()
	if sideLen < 1e-12 {
		return Manifold{}, false
	}
	sideNormal = sideNormal.Mul(1.0 / sideLen)

	negSide := sideNormal.Mul(-1)
	refC := refNormal.Dot(v1)
	negC := negSide.Dot(v1)
	posC := sideNormal.Dot(v2)

	// Clip against left and right side planes
	clipped, nClip := clipSegmentToLine(incSeg, sideNormal, sideNormal.Dot(v1))
	if nClip < 2 {
		return Manifold{}, false
	}
	clipped, nClip = clipSegmentToLine(clipped, negSide, -posC)
	_ = negC
	if nClip < 2 {
		return Manifold{}, false
	}

	var m Manifold
	m.IdxA = idxA
	m.IdxB = idxB
	m.IDA = a.ID
	m.IDB = b.ID
	if flip {
		m.Normal = refNormal.Mul(-1)
	} else {
		m.Normal = refNormal
	}

	for i := 0; i < 2; i++ {
		sep := refNormal.Dot(clipped[i]) - refC
		if sep <= 0 {
			m.Points[m.Count] = ContactPoint{
				Pos:    clipped[i],
				Pen:    -sep,
				FeatID: uint64(refFace)*1000 + uint64(incFace)*10 + uint64(i) + 1,
			}
			m.Count++
		}
	}
	if m.Count == 0 {
		return Manifold{}, false
	}
	return m, true
}
