package rayx

import "math"

// PrimKind distinguishes triangles and spheres stored in the SAH-BVH.
type PrimKind uint8

const (
	PrimTriangle PrimKind = iota
	PrimSphere
)

// Primitive is a value-type geometric primitive stored in a flat arena.
type Primitive struct {
	Kind       PrimKind
	V0, V1, V2 Vec3 // Triangle vertices (or V0 = Center, V1.X = Radius for Sphere)
	Normal     Vec3 // Precomputed face normal for Triangle
	Centroid   Vec3
	BBox       AABB
	MatID      int
}

// Hit records a ray intersection.
type Hit struct {
	T         float64
	Point     Vec3
	Normal    Vec3
	FrontFace bool
	MatID     int
}

// BVHNode is a compact flat-array BVH node.
type BVHNode struct {
	BBox        AABB
	LeftOrFirst int
	Right       int
	Count       int
}

// BVH is a binned Surface Area Heuristic Bounding Volume Hierarchy.
type BVH struct {
	Prims    []Primitive
	Indices  []int
	Nodes    []BVHNode
	MaxDepth int
}

const numSAHBins = 12

type sahBin struct {
	bbox  AABB
	count int
}

// BuildSAH builds a 12-bin SAH-BVH over prims.
func BuildSAH(prims []Primitive) *BVH {
	n := len(prims)
	indices := make([]int, n)
	for i := 0; i < n; i++ {
		indices[i] = i
	}
	bvh := &BVH{
		Prims:   prims,
		Indices: indices,
		Nodes:   make([]BVHNode, 0, maxInt(1, 2*n)),
	}
	if n == 0 {
		return bvh
	}
	bvh.buildNode(0, n, 1)
	return bvh
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (b *BVH) buildNode(start, end, depth int) int {
	if depth > b.MaxDepth {
		b.MaxDepth = depth
	}
	nodeID := len(b.Nodes)
	b.Nodes = append(b.Nodes, BVHNode{})

	nodeBox := EmptyAABB()
	centBox := EmptyAABB()
	for k := start; k < end; k++ {
		p := b.Prims[b.Indices[k]]
		nodeBox = nodeBox.Union(p.BBox)
		centBox = centBox.ExpandPoint(p.Centroid)
	}

	n := end - start
	if n <= 4 {
		b.Nodes[nodeID] = BVHNode{BBox: nodeBox, LeftOrFirst: start, Count: n}
		return nodeID
	}

	nodeArea := nodeBox.SurfaceArea()
	if nodeArea <= 1e-12 {
		b.Nodes[nodeID] = BVHNode{BBox: nodeBox, LeftOrFirst: start, Count: n}
		return nodeID
	}

	bestCost := float64(n)
	bestAxis := -1
	bestSplit := -1

	const cTrav = 0.25
	var bins [numSAHBins]sahBin
	var leftArea [numSAHBins - 1]float64
	var leftCnt [numSAHBins - 1]int

	for axis := 0; axis < 3; axis++ {
		ext := centBox.Extent(axis)
		if ext < 1e-9 {
			continue
		}
		for i := 0; i < numSAHBins; i++ {
			bins[i] = sahBin{bbox: EmptyAABB(), count: 0}
		}
		scale := float64(numSAHBins) / ext
		minC := centBox.Min.At(axis)
		for k := start; k < end; k++ {
			p := b.Prims[b.Indices[k]]
			binIdx := int((p.Centroid.At(axis) - minC) * scale)
			if binIdx < 0 {
				binIdx = 0
			} else if binIdx >= numSAHBins {
				binIdx = numSAHBins - 1
			}
			bins[binIdx].count++
			bins[binIdx].bbox = bins[binIdx].bbox.Union(p.BBox)
		}

		curBox := EmptyAABB()
		curCnt := 0
		for i := 0; i < numSAHBins-1; i++ {
			if bins[i].count > 0 {
				curBox = curBox.Union(bins[i].bbox)
				curCnt += bins[i].count
			}
			leftCnt[i] = curCnt
			leftArea[i] = curBox.SurfaceArea()
		}

		curBox = EmptyAABB()
		curCnt = 0
		for i := numSAHBins - 1; i >= 1; i-- {
			if bins[i].count > 0 {
				curBox = curBox.Union(bins[i].bbox)
				curCnt += bins[i].count
			}
			rArea := curBox.SurfaceArea()
			lCnt := leftCnt[i-1]
			if lCnt == 0 || curCnt == 0 {
				continue
			}
			cost := cTrav + (leftArea[i-1]*float64(lCnt)+rArea*float64(curCnt))/nodeArea
			if cost < bestCost {
				bestCost = cost
				bestAxis = axis
				bestSplit = i - 1
			}
		}
	}

	if bestAxis == -1 {
		b.Nodes[nodeID] = BVHNode{BBox: nodeBox, LeftOrFirst: start, Count: n}
		return nodeID
	}

	// Partition indices in [start, end) around bestSplit along bestAxis.
	ext := centBox.Extent(bestAxis)
	scale := float64(numSAHBins) / ext
	minC := centBox.Min.At(bestAxis)
	lo := start
	hi := end - 1
	for lo <= hi {
		p := b.Prims[b.Indices[lo]]
		binIdx := int((p.Centroid.At(bestAxis) - minC) * scale)
		if binIdx < 0 {
			binIdx = 0
		} else if binIdx >= numSAHBins {
			binIdx = numSAHBins - 1
		}
		if binIdx <= bestSplit {
			lo++
		} else {
			b.Indices[lo], b.Indices[hi] = b.Indices[hi], b.Indices[lo]
			hi--
		}
	}
	mid := lo
	if mid == start || mid == end {
		mid = start + n/2
	}

	leftID := b.buildNode(start, mid, depth+1)
	rightID := b.buildNode(mid, end, depth+1)
	b.Nodes[nodeID] = BVHNode{
		BBox:        nodeBox,
		LeftOrFirst: leftID,
		Right:       rightID,
		Count:       0,
	}
	return nodeID
}

// Intersect traverses the BVH iteratively with a stack-allocated node stack (zero heap allocs).
func (b *BVH) Intersect(r Ray, tMin, tMax float64) (Hit, bool) {
	if b == nil || len(b.Nodes) == 0 {
		return Hit{}, false
	}
	var stack [128]int
	sp := 0
	stack[sp] = 0
	sp++

	bestT := tMax
	var bestHit Hit
	found := false

	for sp > 0 {
		sp--
		nid := stack[sp]
		node := b.Nodes[nid]
		if !node.BBox.HitSlab(r, tMin, bestT) {
			continue
		}
		if node.Count > 0 {
			end := node.LeftOrFirst + node.Count
			for k := node.LeftOrFirst; k < end; k++ {
				p := b.Prims[b.Indices[k]]
				if h, ok := intersectPrim(p, r, tMin, bestT); ok {
					bestT = h.T
					bestHit = h
					found = true
				}
			}
		} else {
			if sp+2 <= len(stack) {
				stack[sp] = node.Right
				stack[sp+1] = node.LeftOrFirst
				sp += 2
			}
		}
	}
	return bestHit, found
}

// IntersectAny tests whether any primitive hits within (tMin, tMax) for shadow rays.
func (b *BVH) IntersectAny(r Ray, tMin, tMax float64) bool {
	if b == nil || len(b.Nodes) == 0 {
		return false
	}
	var stack [128]int
	sp := 0
	stack[sp] = 0
	sp++

	for sp > 0 {
		sp--
		nid := stack[sp]
		node := b.Nodes[nid]
		if !node.BBox.HitSlab(r, tMin, tMax) {
			continue
		}
		if node.Count > 0 {
			end := node.LeftOrFirst + node.Count
			for k := node.LeftOrFirst; k < end; k++ {
				p := b.Prims[b.Indices[k]]
				if _, ok := intersectPrim(p, r, tMin, tMax); ok {
					return true
				}
			}
		} else {
			if sp+2 <= len(stack) {
				stack[sp] = node.Right
				stack[sp+1] = node.LeftOrFirst
				sp += 2
			}
		}
	}
	return false
}

func intersectPrim(p Primitive, r Ray, tMin, tMax float64) (Hit, bool) {
	if p.Kind == PrimSphere {
		return intersectSphere(p.V0, p.V1.X, p.MatID, r, tMin, tMax)
	}
	return intersectTriMollerTrumbore(p, r, tMin, tMax)
}

func intersectTriMollerTrumbore(p Primitive, r Ray, tMin, tMax float64) (Hit, bool) {
	e1 := p.V1.Sub(p.V0)
	e2 := p.V2.Sub(p.V0)
	h := r.Dir.Cross(e2)
	a := e1.Dot(h)
	if a > -1e-10 && a < 1e-10 {
		return Hit{}, false
	}
	f := 1.0 / a
	s := r.Origin.Sub(p.V0)
	u := f * s.Dot(h)
	if u < 0.0 || u > 1.0 {
		return Hit{}, false
	}
	q := s.Cross(e1)
	v := f * r.Dir.Dot(q)
	if v < 0.0 || u+v > 1.0 {
		return Hit{}, false
	}
	t := f * e2.Dot(q)
	if t <= tMin || t >= tMax {
		return Hit{}, false
	}
	outward := p.Normal
	front := r.Dir.Dot(outward) < 0
	if !front {
		outward = outward.Neg()
	}
	return Hit{
		T:         t,
		Point:     r.At(t),
		Normal:    outward,
		FrontFace: front,
		MatID:     p.MatID,
	}, true
}

func intersectSphere(center Vec3, radius float64, matID int, r Ray, tMin, tMax float64) (Hit, bool) {
	oc := r.Origin.Sub(center)
	a := r.Dir.LenSq()
	halfB := oc.Dot(r.Dir)
	c := oc.LenSq() - radius*radius
	disc := halfB*halfB - a*c
	if disc < 0 {
		return Hit{}, false
	}
	sqrtd := math.Sqrt(disc)
	root := (-halfB - sqrtd) / a
	if root <= tMin || root >= tMax {
		root = (-halfB + sqrtd) / a
		if root <= tMin || root >= tMax {
			return Hit{}, false
		}
	}
	pt := r.At(root)
	outward := pt.Sub(center).Div(radius)
	front := r.Dir.Dot(outward) < 0
	if !front {
		outward = outward.Neg()
	}
	return Hit{
		T:         root,
		Point:     pt,
		Normal:    outward,
		FrontFace: front,
		MatID:     matID,
	}, true
}
