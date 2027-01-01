package phys2dx

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/svgx"
)

type warmCacheEntry struct {
	points [2]ContactPoint
	count  int
}

// World holds rigid bodies, joints, solver settings, and warm-start cache.
type World struct {
	Gravity       Vec2
	Dt            float64
	Steps         int
	VelocityIters int
	PositionIters int
	Bodies        []Body
	Joints        []Joint
	idToIdx       *mapx.Map[int, int]
	warmCache     *mapx.Map[uint64, warmCacheEntry]
	CellSize      float64
}

// NewWorld creates an initialized World.
func NewWorld() *World {
	return &World{
		Gravity:       Vec2{0, -9.81},
		Dt:            1.0 / 60.0,
		Steps:         600,
		VelocityIters: 10,
		PositionIters: 4,
		CellSize:      2.0,
		idToIdx: mapx.New[int, int](
			func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 },
			func(a, b int) bool { return a == b },
		),
		warmCache: mapx.New[uint64, warmCacheEntry](
			func(k uint64) uint64 { return k ^ (k >> 33) },
			func(a, b uint64) bool { return a == b },
		),
	}
}

func (w *World) rebuildIndex() {
	w.idToIdx = mapx.NewCap[int, int](
		len(w.Bodies)+8,
		func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 },
		func(a, b int) bool { return a == b },
	)
	for i := range w.Bodies {
		w.idToIdx.Put(w.Bodies[i].ID, i)
	}
}

// ParseSceneJSON parses a #86 JSON scene via #11 jsonx.
func ParseSceneJSON(data []byte) (*World, error) {
	root, err := jsonx.Parse(data, jsonx.DefaultMaxDepth)
	if err != nil {
		return nil, fmt.Errorf("scene json: %w", err)
	}
	if root == nil || root.Kind != jsonx.KindObject {
		return nil, errors.New("scene json: root must be object")
	}

	w := NewWorld()
	if gv, ok := root.ObjGet("gravity"); ok {
		g, err := jsonVec2(gv)
		if err != nil {
			return nil, fmt.Errorf("gravity: %w", err)
		}
		w.Gravity = g
	}
	if dv, ok := root.ObjGet("dt"); ok {
		dt, err := dv.Float64()
		if err != nil || dt <= 0 || math.IsNaN(dt) || math.IsInf(dt, 0) {
			return nil, errors.New("invalid dt")
		}
		w.Dt = dt
	}
	if sv, ok := root.ObjGet("steps"); ok {
		st, err := sv.Float64()
		if err != nil || st < 1 {
			return nil, errors.New("invalid steps")
		}
		w.Steps = int(st)
	}
	if vv, ok := root.ObjGet("velocity_iters"); ok {
		vi, err := vv.Float64()
		if err != nil || vi < 1 {
			return nil, errors.New("invalid velocity_iters")
		}
		w.VelocityIters = int(vi)
	}
	if pv, ok := root.ObjGet("position_iters"); ok {
		pi, err := pv.Float64()
		if err != nil || pi < 1 {
			return nil, errors.New("invalid position_iters")
		}
		w.PositionIters = int(pi)
	}

	bv, ok := root.ObjGet("bodies")
	if !ok || bv.Kind != jsonx.KindArray {
		return nil, errors.New("scene missing bodies array")
	}

	sumDim := 0.0
	dynCnt := 0
	for i, item := range bv.Arr {
		b, dim, err := parseBody(item, i)
		if err != nil {
			return nil, fmt.Errorf("body[%d]: %w", i, err)
		}
		if w.idToIdx.Has(b.ID) {
			return nil, fmt.Errorf("duplicate body id %d", b.ID)
		}
		w.idToIdx.Put(b.ID, len(w.Bodies))
		w.Bodies = append(w.Bodies, b)
		if !b.Static && dim > 0 {
			sumDim += dim
			dynCnt++
		}
	}
	if dynCnt > 0 {
		avg := sumDim / float64(dynCnt)
		if avg > 0.1 {
			w.CellSize = avg * 2.0
		}
	}

	if jv, ok := root.ObjGet("joints"); ok {
		if jv.Kind != jsonx.KindArray {
			return nil, errors.New("joints must be array")
		}
		for i, item := range jv.Arr {
			j, err := parseJoint(item, w.idToIdx)
			if err != nil {
				return nil, fmt.Errorf("joint[%d]: %w", i, err)
			}
			w.Joints = append(w.Joints, j)
		}
	}
	return w, nil
}

func jsonVec2(v *jsonx.Value) (Vec2, error) {
	if v == nil || v.Kind != jsonx.KindArray || len(v.Arr) != 2 {
		return Vec2{}, errors.New("expected [x,y] array")
	}
	x, err := v.Arr[0].Float64()
	if err != nil || math.IsNaN(x) || math.IsInf(x, 0) {
		return Vec2{}, errors.New("invalid x")
	}
	y, err := v.Arr[1].Float64()
	if err != nil || math.IsNaN(y) || math.IsInf(y, 0) {
		return Vec2{}, errors.New("invalid y")
	}
	return Vec2{x, y}, nil
}

func parseBody(v *jsonx.Value, fallbackID int) (Body, float64, error) {
	if v == nil || v.Kind != jsonx.KindObject {
		return Body{}, 0, errors.New("body must be object")
	}
	b := Body{
		ID:          fallbackID,
		Friction:    0.5,
		Restitution: 0.0,
	}
	if idv, ok := v.ObjGet("id"); ok {
		f, err := idv.Float64()
		if err != nil {
			return Body{}, 0, errors.New("invalid id")
		}
		b.ID = int(f)
	}
	if tv, ok := v.ObjGet("type"); ok {
		if tv.Kind != jsonx.KindString {
			return Body{}, 0, errors.New("type must be string")
		}
		switch tv.Str {
		case "static":
			b.Static = true
		case "dynamic":
			b.Static = false
		default:
			return Body{}, 0, fmt.Errorf("unknown body type %q", tv.Str)
		}
	}
	if pv, ok := v.ObjGet("pos"); ok {
		p, err := jsonVec2(pv)
		if err != nil {
			return Body{}, 0, err
		}
		b.Pos = p
	}
	if vv, ok := v.ObjGet("vel"); ok {
		vel, err := jsonVec2(vv)
		if err != nil {
			return Body{}, 0, err
		}
		b.Vel = vel
	}
	if av, ok := v.ObjGet("angle"); ok {
		a, err := av.Float64()
		if err != nil {
			return Body{}, 0, err
		}
		b.Angle = a
	}
	if awv, ok := v.ObjGet("ang_vel"); ok {
		aw, err := awv.Float64()
		if err != nil {
			return Body{}, 0, err
		}
		b.AngVel = aw
	}
	if fv, ok := v.ObjGet("friction"); ok {
		f, err := fv.Float64()
		if err != nil || f < 0 {
			return Body{}, 0, errors.New("invalid friction")
		}
		b.Friction = f
	}
	if rv, ok := v.ObjGet("restitution"); ok {
		r, err := rv.Float64()
		if err != nil || r < 0 || r > 1 {
			return Body{}, 0, errors.New("invalid restitution")
		}
		b.Restitution = r
	}

	mass := 1.0
	if !b.Static {
		if mv, ok := v.ObjGet("mass"); ok {
			m, err := mv.Float64()
			if err != nil || m <= 0 || math.IsNaN(m) || math.IsInf(m, 0) {
				return Body{}, 0, errors.New("dynamic body mass must be > 0")
			}
			mass = m
		}
	}

	sv, ok := v.ObjGet("shape")
	if !ok || sv.Kind != jsonx.KindString {
		return Body{}, 0, errors.New("missing shape")
	}

	var dim float64
	var inertia float64
	switch sv.Str {
	case "circle":
		rv, ok := v.ObjGet("r")
		if !ok {
			return Body{}, 0, errors.New("circle missing r")
		}
		r, err := rv.Float64()
		if err != nil || r <= 0 || math.IsNaN(r) || math.IsInf(r, 0) {
			return Body{}, 0, errors.New("circle r must be > 0")
		}
		b.Shape = ShapeCircle
		b.Radius = r
		dim = r * 2
		inertia = 0.5 * mass * r * r

	case "box":
		wv, ok1 := v.ObjGet("w")
		hv, ok2 := v.ObjGet("h")
		if !ok1 || !ok2 {
			return Body{}, 0, errors.New("box missing w or h")
		}
		bw, err1 := wv.Float64()
		bh, err2 := hv.Float64()
		if err1 != nil || err2 != nil || bw <= 0 || bh <= 0 {
			return Body{}, 0, errors.New("box w,h must be > 0")
		}
		hw, hh := bw*0.5, bh*0.5
		b.Shape = ShapePolygon
		b.IsBox = true
		b.BoxW, b.BoxH = bw, bh
		b.LocalVerts = []Vec2{{-hw, -hh}, {hw, -hh}, {hw, hh}, {-hw, hh}}
		b.LocalNorms = computeEdgeNormals(b.LocalVerts)
		dim = math.Max(bw, bh)
		inertia = mass * (bw*bw + bh*bh) / 12.0

	case "polygon":
		vertV, ok := v.ObjGet("vertices")
		if !ok || vertV.Kind != jsonx.KindArray {
			return Body{}, 0, errors.New("polygon missing vertices")
		}
		verts := make([]Vec2, 0, len(vertV.Arr))
		minX, minY := math.Inf(1), math.Inf(1)
		maxX, maxY := math.Inf(-1), math.Inf(-1)
		for _, ptV := range vertV.Arr {
			p, err := jsonVec2(ptV)
			if err != nil {
				return Body{}, 0, err
			}
			verts = append(verts, p)
			if p.X < minX {
				minX = p.X
			}
			if p.Y < minY {
				minY = p.Y
			}
			if p.X > maxX {
				maxX = p.X
			}
			if p.Y > maxY {
				maxY = p.Y
			}
		}
		if err := validateConvexCCW(verts); err != nil {
			return Body{}, 0, err
		}
		b.Shape = ShapePolygon
		b.LocalVerts = verts
		b.LocalNorms = computeEdgeNormals(verts)
		dim = math.Max(maxX-minX, maxY-minY)
		inertia = polygonInertia(verts, mass)

	default:
		return Body{}, 0, fmt.Errorf("unknown shape %q", sv.Str)
	}

	if b.Static {
		b.Mass = 0
		b.InvMass = 0
		b.Inertia = 0
		b.InvInertia = 0
	} else {
		b.Mass = mass
		b.InvMass = 1.0 / mass
		b.Inertia = inertia
		if inertia > 1e-12 {
			b.InvInertia = 1.0 / inertia
		}
	}
	b.syncWorldGeom()
	return b, dim, nil
}

func parseJoint(v *jsonx.Value, idToIdx *mapx.Map[int, int]) (Joint, error) {
	if v == nil || v.Kind != jsonx.KindObject {
		return Joint{}, errors.New("joint must be object")
	}
	tv, ok := v.ObjGet("type")
	if !ok || tv.Kind != jsonx.KindString {
		return Joint{}, errors.New("joint missing type")
	}
	var j Joint
	switch tv.Str {
	case "distance":
		j.Kind = JointDistance
	case "revolute":
		j.Kind = JointRevolute
	default:
		return Joint{}, fmt.Errorf("unknown joint type %q", tv.Str)
	}
	baV, ok1 := v.ObjGet("body_a")
	bbV, ok2 := v.ObjGet("body_b")
	if !ok1 || !ok2 {
		return Joint{}, errors.New("joint missing body_a or body_b")
	}
	ba, err1 := baV.Float64()
	bb, err2 := bbV.Float64()
	if err1 != nil || err2 != nil {
		return Joint{}, errors.New("invalid joint body id")
	}
	j.BodyA = int(ba)
	j.BodyB = int(bb)
	if !idToIdx.Has(j.BodyA) || !idToIdx.Has(j.BodyB) {
		return Joint{}, errors.New("joint references unknown body id")
	}
	if av, ok := v.ObjGet("anchor_a"); ok {
		a, err := jsonVec2(av)
		if err != nil {
			return Joint{}, err
		}
		j.AnchorA = a
	}
	if bv, ok := v.ObjGet("anchor_b"); ok {
		b, err := jsonVec2(bv)
		if err != nil {
			return Joint{}, err
		}
		j.AnchorB = b
	}
	if lv, ok := v.ObjGet("length"); ok {
		l, err := lv.Float64()
		if err != nil || l < 0 {
			return Joint{}, errors.New("invalid joint length")
		}
		j.Length = l
	}
	return j, nil
}

type bodyPair struct {
	idxA int
	idxB int
	idA  int
	idB  int
}

func packCellKey(cx, cy int32) uint64 {
	return (uint64(uint32(cx)) << 32) | uint64(uint32(cy))
}

func broadphasePairs(bodies []Body, aabbs []AABB, cellSize float64) []bodyPair {
	if cellSize <= 0 {
		cellSize = 2.0
	}
	invCell := 1.0 / cellSize
	grid := mapx.NewCap[uint64, []int](
		len(bodies)*4+16,
		func(k uint64) uint64 { return k ^ (k >> 33) * 0xff51afd7ed558ccd },
		func(a, b uint64) bool { return a == b },
	)
	var largeBodies []int

	for i := range bodies {
		bb := aabbs[i]
		x0 := int32(math.Floor(bb.MinX * invCell))
		y0 := int32(math.Floor(bb.MinY * invCell))
		x1 := int32(math.Floor(bb.MaxX * invCell))
		y1 := int32(math.Floor(bb.MaxY * invCell))
		spanX := int64(x1) - int64(x0) + 1
		spanY := int64(y1) - int64(y0) + 1
		if spanX*spanY > 64 {
			largeBodies = append(largeBodies, i)
			continue
		}
		for cy := y0; cy <= y1; cy++ {
			for cx := x0; cx <= x1; cx++ {
				k := packCellKey(cx, cy)
				lst, _ := grid.Get(k)
				lst = append(lst, i)
				grid.Put(k, lst)
			}
		}
	}

	var rawPairs []bodyPair
	emitPair := func(i, j int) {
		if i == j {
			return
		}
		if bodies[i].Static && bodies[j].Static {
			return
		}
		a, b := i, j
		if bodies[b].ID < bodies[a].ID {
			a, b = b, a
		}
		bbA, bbB := aabbs[a], aabbs[b]
		if bbA.MaxX < bbB.MinX || bbB.MaxX < bbA.MinX || bbA.MaxY < bbB.MinY || bbB.MaxY < bbA.MinY {
			return
		}
		rawPairs = append(rawPairs, bodyPair{idxA: a, idxB: b, idA: bodies[a].ID, idB: bodies[b].ID})
	}

	grid.ForEach(func(_ uint64, bucket []int) {
		if len(bucket) < 2 {
			return
		}
		for a := 0; a < len(bucket); a++ {
			for b := a + 1; b < len(bucket); b++ {
				emitPair(bucket[a], bucket[b])
			}
		}
	})

	for _, li := range largeBodies {
		for j := range bodies {
			emitPair(li, j)
		}
	}

	if len(rawPairs) == 0 {
		return nil
	}
	sortx.SortStable(rawPairs, func(a, b bodyPair) int {
		if a.idA < b.idA {
			return -1
		}
		if a.idA > b.idA {
			return 1
		}
		if a.idB < b.idB {
			return -1
		}
		if a.idB > b.idB {
			return 1
		}
		return 0
	})

	// Deduplicate sorted pairs in O(P).
	out := rawPairs[:1]
	for i := 1; i < len(rawPairs); i++ {
		prev := out[len(out)-1]
		cur := rawPairs[i]
		if cur.idA != prev.idA || cur.idB != prev.idB {
			out = append(out, cur)
		}
	}
	return out
}

func pairCacheKey(idA, idB int) uint64 {
	return (uint64(uint32(idA)) << 32) | uint64(uint32(idB))
}

func effectiveMass(a, b *Body, ra, rb, dir Vec2) float64 {
	raCross := ra.Cross(dir)
	rbCross := rb.Cross(dir)
	denom := a.InvMass + b.InvMass + raCross*raCross*a.InvInertia + rbCross*rbCross*b.InvInertia
	if denom < 1e-12 {
		return 0
	}
	return 1.0 / denom
}

func applyImpulse(a, b *Body, ra, rb, imp Vec2) {
	a.Vel = a.Vel.Sub(imp.Mul(a.InvMass))
	a.AngVel -= a.InvInertia * ra.Cross(imp)
	b.Vel = b.Vel.Add(imp.Mul(b.InvMass))
	b.AngVel += b.InvInertia * rb.Cross(imp)
}

// Step advances world by dt seconds using Broadphase Spatial Hash + SAT + Sequential Impulses.
func Step(w *World, dt float64) {
	if w == nil || dt <= 0 {
		return
	}
	if w.idToIdx == nil || w.idToIdx.Len() != len(w.Bodies) {
		w.rebuildIndex()
	}

	aabbs := make([]AABB, len(w.Bodies))
	for i := range w.Bodies {
		aabbs[i] = w.Bodies[i].syncWorldGeom()
	}

	// 1. Broadphase + Narrowphase
	pairs := broadphasePairs(w.Bodies, aabbs, w.CellSize)
	manifolds := make([]Manifold, 0, len(pairs))
	for _, pr := range pairs {
		m, hit := CollideSAT(&w.Bodies[pr.idxA], &w.Bodies[pr.idxB], pr.idxA, pr.idxB)
		if hit && m.Count > 0 {
			// Match warm-start impulses deterministically
			if w.warmCache != nil {
				if cached, ok := w.warmCache.Get(pairCacheKey(m.IDA, m.IDB)); ok {
					for i := 0; i < m.Count; i++ {
						for j := 0; j < cached.count; j++ {
							if m.Points[i].FeatID == cached.points[j].FeatID ||
								m.Points[i].Pos.Sub(cached.points[j].Pos).LenSq() < 0.0025 {
								m.Points[i].JnAcc = cached.points[j].JnAcc
								m.Points[i].JtAcc = cached.points[j].JtAcc
								break
							}
						}
					}
				}
			}
			manifolds = append(manifolds, m)
		}
	}

	// 2. Integrate gravity
	for i := range w.Bodies {
		b := &w.Bodies[i]
		if b.InvMass > 0 {
			b.Vel = b.Vel.Add(w.Gravity.Mul(dt))
		}
	}

	// 3. Warm start manifolds
	for i := range manifolds {
		m := &manifolds[i]
		a := &w.Bodies[m.IdxA]
		b := &w.Bodies[m.IdxB]
		tangent := m.Normal.Perp()
		for k := 0; k < m.Count; k++ {
			cp := &m.Points[k]
			ra := cp.Pos.Sub(a.Pos)
			rb := cp.Pos.Sub(b.Pos)
			imp := m.Normal.Mul(cp.JnAcc).Add(tangent.Mul(cp.JtAcc))
			applyImpulse(a, b, ra, rb, imp)
		}
	}

	// 4. Sequential Impulses PGS velocity iterations
	velIters := w.VelocityIters
	if velIters < 1 {
		velIters = 10
	}
	for iter := 0; iter < velIters; iter++ {
		solveJointsVelocity(w, dt)
		for i := range manifolds {
			m := &manifolds[i]
			a := &w.Bodies[m.IdxA]
			b := &w.Bodies[m.IdxB]
			tangent := m.Normal.Perp()
			mu := math.Sqrt(a.Friction * b.Friction)
			restitution := math.Min(a.Restitution, b.Restitution)

			for k := 0; k < m.Count; k++ {
				cp := &m.Points[k]
				ra := cp.Pos.Sub(a.Pos)
				rb := cp.Pos.Sub(b.Pos)

				// Normal impulse
				va := a.Vel.Add(crossScalarVec(a.AngVel, ra))
				vb := b.Vel.Add(crossScalarVec(b.AngVel, rb))
				rv := vb.Sub(va)
				vn := rv.Dot(m.Normal)

				e := 0.0
				if math.Abs(vn) > 1.0 {
					e = restitution
				}
				emN := effectiveMass(a, b, ra, rb, m.Normal)
				jnDelta := -(1.0 + e) * vn * emN
				oldJn := cp.JnAcc
				cp.JnAcc = math.Max(0.0, oldJn+jnDelta)
				jn := cp.JnAcc - oldJn
				applyImpulse(a, b, ra, rb, m.Normal.Mul(jn))

				// Tangent Coulomb friction
				va = a.Vel.Add(crossScalarVec(a.AngVel, ra))
				vb = b.Vel.Add(crossScalarVec(b.AngVel, rb))
				rv2 := vb.Sub(va)
				vt := rv2.Dot(tangent)
				emT := effectiveMass(a, b, ra, rb, tangent)
				jtDelta := -vt * emT
				maxFriction := mu * cp.JnAcc
				oldJt := cp.JtAcc
				newJt := oldJt + jtDelta
				if newJt > maxFriction {
					newJt = maxFriction
				} else if newJt < -maxFriction {
					newJt = -maxFriction
				}
				cp.JtAcc = newJt
				jt := newJt - oldJt
				applyImpulse(a, b, ra, rb, tangent.Mul(jt))
			}
		}
	}

	// Update warm-start cache deterministically
	if w.warmCache != nil {
		w.warmCache = mapx.NewCap[uint64, warmCacheEntry](
			len(manifolds)+8,
			func(k uint64) uint64 { return k ^ (k >> 33) },
			func(a, b uint64) bool { return a == b },
		)
		for _, m := range manifolds {
			w.warmCache.Put(pairCacheKey(m.IDA, m.IDB), warmCacheEntry{
				points: m.Points,
				count:  m.Count,
			})
		}
	}

	// 5. Integrate positions
	for i := range w.Bodies {
		b := &w.Bodies[i]
		if b.InvMass > 0 {
			b.Pos = b.Pos.Add(b.Vel.Mul(dt))
			b.Angle += b.AngVel * dt
		}
	}

	// 6. Non-linear position correction (Baumgarte slop)
	posIters := w.PositionIters
	if posIters < 1 {
		posIters = 4
	}
	const slop = 0.005
	const percent = 0.35
	for iter := 0; iter < posIters; iter++ {
		for i := range manifolds {
			m := &manifolds[i]
			a := &w.Bodies[m.IdxA]
			b := &w.Bodies[m.IdxB]
			if a.InvMass == 0 && b.InvMass == 0 {
				continue
			}
			a.syncWorldGeom()
			b.syncWorldGeom()
			fresh, ok := CollideSAT(a, b, m.IdxA, m.IdxB)
			if !ok || fresh.Count == 0 {
				continue
			}
			maxPen := 0.0
			for k := 0; k < fresh.Count; k++ {
				if fresh.Points[k].Pen > maxPen {
					maxPen = fresh.Points[k].Pen
				}
			}
			corr := math.Max(0.0, maxPen-slop) * percent
			if corr <= 0 {
				continue
			}
			invMassSum := a.InvMass + b.InvMass
			if invMassSum <= 1e-12 {
				continue
			}
			corrVec := fresh.Normal.Mul(corr / invMassSum)
			a.Pos = a.Pos.Sub(corrVec.Mul(a.InvMass))
			b.Pos = b.Pos.Add(corrVec.Mul(b.InvMass))
		}
		solveJointsPosition(w)
	}
}

func solveJointsVelocity(w *World, dt float64) {
	invDt := 1.0 / dt
	for _, j := range w.Joints {
		idxA, okA := w.idToIdx.Get(j.BodyA)
		idxB, okB := w.idToIdx.Get(j.BodyB)
		if !okA || !okB {
			continue
		}
		a := &w.Bodies[idxA]
		b := &w.Bodies[idxB]
		if a.InvMass == 0 && b.InvMass == 0 {
			continue
		}
		ra := j.AnchorA.Rotate(a.Angle)
		rb := j.AnchorB.Rotate(b.Angle)
		pa := a.Pos.Add(ra)
		pb := b.Pos.Add(rb)
		delta := pb.Sub(pa)

		if j.Kind == JointDistance {
			dist := delta.Len()
			if dist < 1e-9 {
				continue
			}
			dir := delta.Mul(1.0 / dist)
			va := a.Vel.Add(crossScalarVec(a.AngVel, ra))
			vb := b.Vel.Add(crossScalarVec(b.AngVel, rb))
			relV := vb.Sub(va).Dot(dir)
			bias := 0.2 * invDt * (dist - j.Length)
			em := effectiveMass(a, b, ra, rb, dir)
			jn := -(relV + bias) * em
			applyImpulse(a, b, ra, rb, dir.Mul(jn))
		} else {
			// Revolute (2 axes)
			va := a.Vel.Add(crossScalarVec(a.AngVel, ra))
			vb := b.Vel.Add(crossScalarVec(b.AngVel, rb))
			rv := vb.Sub(va)
			bias := delta.Mul(0.2 * invDt)
			for _, axis := range [2]Vec2{{1, 0}, {0, 1}} {
				em := effectiveMass(a, b, ra, rb, axis)
				jn := -(rv.Dot(axis) + bias.Dot(axis)) * em
				applyImpulse(a, b, ra, rb, axis.Mul(jn))
				va = a.Vel.Add(crossScalarVec(a.AngVel, ra))
				vb = b.Vel.Add(crossScalarVec(b.AngVel, rb))
				rv = vb.Sub(va)
			}
		}
	}
}

func solveJointsPosition(w *World) {
	for _, j := range w.Joints {
		idxA, okA := w.idToIdx.Get(j.BodyA)
		idxB, okB := w.idToIdx.Get(j.BodyB)
		if !okA || !okB {
			continue
		}
		a := &w.Bodies[idxA]
		b := &w.Bodies[idxB]
		invSum := a.InvMass + b.InvMass
		if invSum <= 1e-12 {
			continue
		}
		ra := j.AnchorA.Rotate(a.Angle)
		rb := j.AnchorB.Rotate(b.Angle)
		delta := b.Pos.Add(rb).Sub(a.Pos.Add(ra))
		if j.Kind == JointDistance {
			dist := delta.Len()
			if dist < 1e-9 {
				continue
			}
			errDist := dist - j.Length
			corr := delta.Mul((errDist * 0.4) / (dist * invSum))
			a.Pos = a.Pos.Add(corr.Mul(a.InvMass))
			b.Pos = b.Pos.Sub(corr.Mul(b.InvMass))
		} else {
			corr := delta.Mul(0.4 / invSum)
			a.Pos = a.Pos.Add(corr.Mul(a.InvMass))
			b.Pos = b.Pos.Sub(corr.Mul(b.InvMass))
		}
	}
}

// ComputeMetrics returns total kinetic energy and total linear momentum.
func (w *World) ComputeMetrics() (totalKE float64, momentum Vec2) {
	for _, b := range w.Bodies {
		if b.Static {
			continue
		}
		momentum = momentum.Add(b.Vel.Mul(b.Mass))
		totalKE += 0.5*b.Mass*b.Vel.LenSq() + 0.5*b.Inertia*b.AngVel*b.AngVel
	}
	return totalKE, momentum
}

func cleanFloat(f float64) float64 {
	if f == 0 {
		return 0 // eliminate -0.0
	}
	return f
}

func bodiesSnapshotJSON(bodies []Body) *jsonx.Value {
	cp := make([]Body, len(bodies))
	copy(cp, bodies)
	sortx.SortStable(cp, func(a, b Body) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	arr := make([]*jsonx.Value, len(cp))
	for i, b := range cp {
		obj := jsonx.ObjectVal()
		obj.ObjSet("id", jsonx.IntVal(int64(b.ID)))
		obj.ObjSet("pos", jsonx.ArrayVal([]*jsonx.Value{jsonx.FloatVal(cleanFloat(b.Pos.X)), jsonx.FloatVal(cleanFloat(b.Pos.Y))}))
		obj.ObjSet("angle", jsonx.FloatVal(cleanFloat(b.Angle)))
		obj.ObjSet("vel", jsonx.ArrayVal([]*jsonx.Value{jsonx.FloatVal(cleanFloat(b.Vel.X)), jsonx.FloatVal(cleanFloat(b.Vel.Y))}))
		obj.ObjSet("ang_vel", jsonx.FloatVal(cleanFloat(b.AngVel)))
		arr[i] = obj
	}
	return jsonx.ArrayVal(arr)
}

// SimulateToJSON simulates steps and builds the canonical trajectory JSON.
func SimulateToJSON(w *World, steps int, dt float64, snapshotEvery int) *jsonx.Value {
	var frames []*jsonx.Value
	for s := 1; s <= steps; s++ {
		Step(w, dt)
		if snapshotEvery > 0 && (s%snapshotEvery == 0 || s == steps) {
			fr := jsonx.ObjectVal()
			fr.ObjSet("step", jsonx.IntVal(int64(s)))
			fr.ObjSet("bodies", bodiesSnapshotJSON(w.Bodies))
			frames = append(frames, fr)
		}
	}
	ke, mom := w.ComputeMetrics()
	out := jsonx.ObjectVal()
	out.ObjSet("steps", jsonx.IntVal(int64(steps)))
	out.ObjSet("total_ke", jsonx.FloatVal(cleanFloat(ke)))
	out.ObjSet("total_momentum", jsonx.ArrayVal([]*jsonx.Value{jsonx.FloatVal(cleanFloat(mom.X)), jsonx.FloatVal(cleanFloat(mom.Y))}))
	out.ObjSet("bodies", bodiesSnapshotJSON(w.Bodies))
	if snapshotEvery > 0 {
		out.ObjSet("frames", jsonx.ArrayVal(frames))
	}
	return out
}

// ExportSVG exports the current world state as a valid SVG document compatible with #82 svgx.
func ExportSVG(w *World) ([]byte, error) {
	var sb bytes.Buffer
	sb.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" width="640" height="480" viewBox="-12 -12 24 18">` + "\n")
	sb.WriteString(`<rect x="-12" y="-12" width="24" height="18" fill="#181820"/>` + "\n")
	for i := range w.Bodies {
		b := &w.Bodies[i]
		b.syncWorldGeom()
		fill := "#4aa3df"
		if b.Static {
			fill = "#556677"
		}
		if b.Shape == ShapeCircle {
			sb.WriteString(`<circle cx="` + fmtFloat(b.Pos.X) + `" cy="` + fmtFloat(-b.Pos.Y) + `" r="` + fmtFloat(b.Radius) + `" fill="` + fill + `" stroke="#ffffff" stroke-width="0.05"/>` + "\n")
		} else {
			sb.WriteString(`<polygon points="`)
			for k, p := range b.WorldVerts {
				if k > 0 {
					sb.WriteByte(' ')
				}
				sb.WriteString(fmtFloat(p.X) + "," + fmtFloat(-p.Y))
			}
			sb.WriteString(`" fill="` + fill + `" stroke="#ffffff" stroke-width="0.05"/>` + "\n")
		}
	}
	sb.WriteString(`</svg>` + "\n")
	out := sb.Bytes()
	// Verify valid SVG via #82 svgx
	if _, err := svgx.ParseSVG(out); err != nil {
		return nil, err
	}
	return out, nil
}

func fmtFloat(f float64) string {
	return strconv.FormatFloat(f, 'f', 4, 64)
}
