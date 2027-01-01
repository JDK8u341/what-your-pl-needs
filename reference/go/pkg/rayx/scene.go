package rayx

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pngx"
)

// MaterialKind identifies supported PBR/Whitted surface shaders.
type MaterialKind uint8

const (
	MatLambertian MaterialKind = iota
	MatMetal
	MatDielectric
)

// Material defines optical properties of a surface.
type Material struct {
	Kind   MaterialKind
	Albedo Vec3
	Fuzz   float64
	IOR    float64
}

type materialEntry struct {
	Name string
	Mat  Material
}

// Camera defines a perspective pinhole camera.
type Camera struct {
	LookFrom Vec3
	LookAt   Vec3
	Up       Vec3
	VFovDeg  float64
}

// Light defines a point/spherical light source.
type Light struct {
	Pos    Vec3
	Color  Vec3
	Radius float64
}

// Plane defines an infinite plane primitive.
type Plane struct {
	Point  Vec3
	Normal Vec3
	MatID  int
}

// Scene holds parsed geometry, materials, lights, camera, and compiled SAH-BVH.
type Scene struct {
	Camera     Camera
	Background Vec3
	Lights     []Light
	Materials  []Material
	Planes     []Plane
	BVH        *BVH
	PrimCount  int
}

// RenderOptions configures offline rendering.
type RenderOptions struct {
	Width    int
	Height   int
	Samples  int
	MaxDepth int
	Seed     uint64
	Workers  int
}

// ParseSceneJSON parses a scene JSON file (resolving relative .obj paths from baseDir).
func ParseSceneJSON(data []byte, baseDir string) (*Scene, error) {
	root, err := jsonx.Parse(data, jsonx.DefaultMaxDepth)
	if err != nil {
		return nil, fmt.Errorf("scene json: %w", err)
	}
	if root == nil || root.Kind != jsonx.KindObject {
		return nil, errors.New("scene json: root must be object")
	}

	sc := &Scene{
		Camera: Camera{
			LookFrom: Vec3{0, 1, 4},
			LookAt:   Vec3{0, 1, 0},
			Up:       Vec3{0, 1, 0},
			VFovDeg:  45,
		},
		Background: Vec3{0.1, 0.15, 0.2},
	}

	if camVal, ok := root.ObjGet("camera"); ok {
		if camVal.Kind != jsonx.KindObject {
			return nil, errors.New("scene json: camera must be object")
		}
		if v, ok := camVal.ObjGet("look_from"); ok {
			p, err := jsonVec3(v)
			if err != nil {
				return nil, fmt.Errorf("camera.look_from: %w", err)
			}
			sc.Camera.LookFrom = p
		}
		if v, ok := camVal.ObjGet("look_at"); ok {
			p, err := jsonVec3(v)
			if err != nil {
				return nil, fmt.Errorf("camera.look_at: %w", err)
			}
			sc.Camera.LookAt = p
		}
		if v, ok := camVal.ObjGet("up"); ok {
			p, err := jsonVec3(v)
			if err != nil {
				return nil, fmt.Errorf("camera.up: %w", err)
			}
			sc.Camera.Up = p
		}
		if v, ok := camVal.ObjGet("vfov_deg"); ok {
			f, err := v.Float64()
			if err != nil || f <= 0 || f >= 180 {
				return nil, errors.New("camera.vfov_deg out of range")
			}
			sc.Camera.VFovDeg = f
		}
	}

	if bgVal, ok := root.ObjGet("background"); ok {
		p, err := jsonVec3(bgVal)
		if err != nil {
			return nil, fmt.Errorf("background: %w", err)
		}
		sc.Background = p
	}

	var matTable []materialEntry
	lookupMat := func(name string) (int, bool) {
		for i, e := range matTable {
			if e.Name == name {
				return i, true
			}
		}
		return -1, false
	}

	if matsVal, ok := root.ObjGet("materials"); ok {
		if matsVal.Kind != jsonx.KindObject {
			return nil, errors.New("materials must be object")
		}
		var matErr error
		for _, mem := range matsVal.ObjEntriesSortedUTF16() {
			m, err := parseMaterial(mem.Value)
			if err != nil {
				matErr = fmt.Errorf("material %q: %w", mem.Key, err)
				break
			}
			matTable = append(matTable, materialEntry{Name: mem.Key, Mat: m})
			sc.Materials = append(sc.Materials, m)
		}
		if matErr != nil {
			return nil, matErr
		}
	}
	if len(sc.Materials) == 0 {
		sc.Materials = append(sc.Materials, Material{Kind: MatLambertian, Albedo: Vec3{0.7, 0.7, 0.7}})
		matTable = append(matTable, materialEntry{Name: "default", Mat: sc.Materials[0]})
	}

	if lightsVal, ok := root.ObjGet("lights"); ok {
		if lightsVal.Kind != jsonx.KindArray {
			return nil, errors.New("lights must be array")
		}
		for _, lv := range lightsVal.Arr {
			if lv.Kind != jsonx.KindObject {
				return nil, errors.New("light must be object")
			}
			var l Light
			if pv, ok := lv.ObjGet("pos"); ok {
				p, err := jsonVec3(pv)
				if err != nil {
					return nil, err
				}
				l.Pos = p
			}
			if cv, ok := lv.ObjGet("color"); ok {
				c, err := jsonVec3(cv)
				if err != nil {
					return nil, err
				}
				l.Color = c
			}
			if rv, ok := lv.ObjGet("radius"); ok {
				r, err := rv.Float64()
				if err != nil {
					return nil, err
				}
				l.Radius = r
			}
			sc.Lights = append(sc.Lights, l)
		}
	}

	var prims []Primitive
	if objsVal, ok := root.ObjGet("objects"); ok {
		if objsVal.Kind != jsonx.KindArray {
			return nil, errors.New("objects must be array")
		}
		for _, ov := range objsVal.Arr {
			if ov.Kind != jsonx.KindObject {
				return nil, errors.New("object must be object")
			}
			typV, ok := ov.ObjGet("type")
			if !ok || typV.Kind != jsonx.KindString {
				return nil, errors.New("object missing string type")
			}
			matID := 0
			if mv, ok := ov.ObjGet("material"); ok {
				if mv.Kind != jsonx.KindString {
					return nil, errors.New("object.material must be string")
				}
				id, found := lookupMat(mv.Str)
				if !found {
					return nil, fmt.Errorf("unknown material %q", mv.Str)
				}
				matID = id
			}

			switch typV.Str {
			case "sphere":
				cv, ok := ov.ObjGet("center")
				if !ok {
					return nil, errors.New("sphere missing center")
				}
				c, err := jsonVec3(cv)
				if err != nil {
					return nil, err
				}
				rv, ok := ov.ObjGet("radius")
				if !ok {
					return nil, errors.New("sphere missing radius")
				}
				r, err := rv.Float64()
				if err != nil || r <= 0 {
					return nil, errors.New("invalid sphere radius")
				}
				radVec := Vec3{r, r, r}
				prims = append(prims, Primitive{
					Kind:     PrimSphere,
					V0:       c,
					V1:       Vec3{X: r},
					Centroid: c,
					BBox:     AABB{Min: c.Sub(radVec), Max: c.Add(radVec)},
					MatID:    matID,
				})

			case "plane":
				pv, ok := ov.ObjGet("point")
				if !ok {
					return nil, errors.New("plane missing point")
				}
				pt, err := jsonVec3(pv)
				if err != nil {
					return nil, err
				}
				nv, ok := ov.ObjGet("normal")
				if !ok {
					return nil, errors.New("plane missing normal")
				}
				nm, err := jsonVec3(nv)
				if err != nil {
					return nil, err
				}
				sc.Planes = append(sc.Planes, Plane{Point: pt, Normal: nm.Unit(), MatID: matID})

			case "obj":
				pv, ok := ov.ObjGet("path")
				if !ok || pv.Kind != jsonx.KindString {
					return nil, errors.New("obj missing path")
				}
				objPath := pv.Str
				if !filepath.IsAbs(objPath) && baseDir != "" {
					cand := filepath.Join(baseDir, objPath)
					if _, err := os.Stat(cand); err == nil {
						objPath = cand
					}
				}
				scale := 1.0
				if sv, ok := ov.ObjGet("scale"); ok {
					f, err := sv.Float64()
					if err != nil {
						return nil, err
					}
					scale = f
				}
				var trans Vec3
				if tv, ok := ov.ObjGet("translate"); ok {
					v, err := jsonVec3(tv)
					if err != nil {
						return nil, err
					}
					trans = v
				}
				objBytes, err := os.ReadFile(objPath)
				if err != nil {
					return nil, fmt.Errorf("read obj %q: %w", objPath, err)
				}
				tris, err := parseOBJTriangles(objBytes, scale, trans, matID)
				if err != nil {
					return nil, fmt.Errorf("parse obj %q: %w", objPath, err)
				}
				prims = append(prims, tris...)

			default:
				return nil, fmt.Errorf("unsupported object type %q", typV.Str)
			}
		}
	}

	sc.PrimCount = len(prims) + len(sc.Planes)
	sc.BVH = BuildSAH(prims)
	return sc, nil
}

func jsonVec3(v *jsonx.Value) (Vec3, error) {
	if v == nil || v.Kind != jsonx.KindArray || len(v.Arr) != 3 {
		return Vec3{}, errors.New("expected [x,y,z] array")
	}
	x, err := v.Arr[0].Float64()
	if err != nil {
		return Vec3{}, err
	}
	y, err := v.Arr[1].Float64()
	if err != nil {
		return Vec3{}, err
	}
	z, err := v.Arr[2].Float64()
	if err != nil {
		return Vec3{}, err
	}
	return Vec3{x, y, z}, nil
}

func parseMaterial(v *jsonx.Value) (Material, error) {
	if v == nil || v.Kind != jsonx.KindObject {
		return Material{}, errors.New("material must be object")
	}
	tv, ok := v.ObjGet("type")
	if !ok || tv.Kind != jsonx.KindString {
		return Material{}, errors.New("material missing type")
	}
	m := Material{Albedo: Vec3{1, 1, 1}, IOR: 1.5}
	if av, ok := v.ObjGet("albedo"); ok {
		a, err := jsonVec3(av)
		if err != nil {
			return Material{}, err
		}
		m.Albedo = a
	}
	if fv, ok := v.ObjGet("fuzz"); ok {
		f, err := fv.Float64()
		if err != nil {
			return Material{}, err
		}
		if f < 0 {
			f = 0
		} else if f > 1 {
			f = 1
		}
		m.Fuzz = f
	}
	if iv, ok := v.ObjGet("ior"); ok {
		ior, err := iv.Float64()
		if err != nil || ior <= 0 {
			return Material{}, errors.New("invalid ior")
		}
		m.IOR = ior
	}
	switch tv.Str {
	case "lambertian":
		m.Kind = MatLambertian
	case "metal":
		m.Kind = MatMetal
	case "dielectric":
		m.Kind = MatDielectric
	default:
		return Material{}, fmt.Errorf("unknown material type %q", tv.Str)
	}
	return m, nil
}

func parseOBJTriangles(data []byte, scale float64, trans Vec3, matID int) ([]Primitive, error) {
	var verts []Vec3
	var tris []Primitive

	lines := strings.Split(string(data), "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || line[0] == '#' {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "v":
			if len(fields) < 4 {
				return nil, fmt.Errorf("malformed vertex line %q", line)
			}
			x, err1 := strconv.ParseFloat(fields[1], 64)
			y, err2 := strconv.ParseFloat(fields[2], 64)
			z, err3 := strconv.ParseFloat(fields[3], 64)
			if err1 != nil || err2 != nil || err3 != nil {
				return nil, fmt.Errorf("invalid vertex coords in %q", line)
			}
			verts = append(verts, Vec3{x*scale + trans.X, y*scale + trans.Y, z*scale + trans.Z})

		case "f":
			if len(fields) < 4 {
				return nil, fmt.Errorf("malformed face line %q", line)
			}
			idxList := make([]int, 0, len(fields)-1)
			for _, tok := range fields[1:] {
				slash := strings.IndexByte(tok, '/')
				vStr := tok
				if slash >= 0 {
					vStr = tok[:slash]
				}
				vi, err := strconv.Atoi(vStr)
				if err != nil {
					return nil, fmt.Errorf("invalid face index %q", tok)
				}
				if vi > 0 {
					vi--
				} else if vi < 0 {
					vi = len(verts) + vi
				} else {
					return nil, errors.New("obj vertex index 0 out of bounds")
				}
				if vi < 0 || vi >= len(verts) {
					return nil, fmt.Errorf("obj vertex index %d out of bounds (verts=%d)", vi, len(verts))
				}
				idxList = append(idxList, vi)
			}
			// Fan triangulate
			v0 := verts[idxList[0]]
			for k := 1; k+1 < len(idxList); k++ {
				v1 := verts[idxList[k]]
				v2 := verts[idxList[k+1]]
				n := v1.Sub(v0).Cross(v2.Sub(v0)).Unit()
				if n.LenSq() < 1e-18 {
					n = Vec3{0, 1, 0}
				}
				bb := EmptyAABB().ExpandPoint(v0).ExpandPoint(v1).ExpandPoint(v2)
				// Pad slightly to avoid zero-thickness AABB precision misses.
				eps := Vec3{1e-6, 1e-6, 1e-6}
				bb.Min = bb.Min.Sub(eps)
				bb.Max = bb.Max.Add(eps)
				tris = append(tris, Primitive{
					Kind:     PrimTriangle,
					V0:       v0,
					V1:       v1,
					V2:       v2,
					Normal:   n,
					Centroid: v0.Add(v1).Add(v2).Div(3.0),
					BBox:     bb,
					MatID:    matID,
				})
			}
		}
	}
	return tris, nil
}

// BenchBVHJSON builds canonical stats JSON for bench-bvh.
func BenchBVHJSON(sc *Scene) *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("primitives", jsonx.IntVal(int64(sc.PrimCount)))
	nodes := 0
	depth := 0
	if sc.BVH != nil {
		nodes = len(sc.BVH.Nodes)
		depth = sc.BVH.MaxDepth
	}
	obj.ObjSet("bvh_nodes", jsonx.IntVal(int64(nodes)))
	obj.ObjSet("max_depth", jsonx.IntVal(int64(depth)))
	return obj
}

// RenderScene renders the Scene deterministically into an RGBA8 pngx.Image.
func RenderScene(sc *Scene, opts RenderOptions) (*pngx.Image, error) {
	if sc == nil {
		return nil, errors.New("rayx: nil scene")
	}
	w := opts.Width
	h := opts.Height
	samples := opts.Samples
	maxDepth := opts.MaxDepth
	workers := opts.Workers
	if w <= 0 {
		w = 320
	}
	if h <= 0 {
		h = 240
	}
	if samples <= 0 {
		samples = 4
	}
	if maxDepth < 1 {
		maxDepth = 8
	}
	if workers < 1 {
		workers = 1
	}

	aspect := float64(w) / float64(h)
	theta := sc.Camera.VFovDeg * math.Pi / 180.0
	halfH := math.Tan(theta * 0.5)
	viewportH := 2.0 * halfH
	viewportW := aspect * viewportH

	cw := sc.Camera.LookFrom.Sub(sc.Camera.LookAt).Unit()
	cu := sc.Camera.Up.Cross(cw).Unit()
	cv := cw.Cross(cu)

	horiz := cu.Mul(viewportW)
	vert := cv.Mul(viewportH)
	lowerLeft := sc.Camera.LookFrom.Sub(horiz.Mul(0.5)).Sub(vert.Mul(0.5)).Sub(cw)

	rgba := make([]byte, w*h*4)

	renderRow := func(y int) {
		for x := 0; x < w; x++ {
			var acc Vec3
			for s := 0; s < samples; s++ {
				seed := pixelSeed(opts.Seed, x, y, s)
				rng := logx.NewSplitMix64(seed)
				var u, v float64
				if samples == 1 {
					u = (float64(x) + 0.5) / float64(w)
					v = (float64(h-1-y) + 0.5) / float64(h)
				} else {
					u = (float64(x) + rngFloat(rng)) / float64(w)
					v = (float64(h-1-y) + rngFloat(rng)) / float64(h)
				}
				dir := lowerLeft.Add(horiz.Mul(u)).Add(vert.Mul(v)).Sub(sc.Camera.LookFrom).Unit()
				ray := NewRay(sc.Camera.LookFrom, dir)
				acc = acc.Add(sc.traceRay(ray, maxDepth, rng))
			}
			invS := 1.0 / float64(samples)
			r := clampGamma(acc.X * invS)
			g := clampGamma(acc.Y * invS)
			b := clampGamma(acc.Z * invS)
			off := (y*w + x) * 4
			rgba[off] = uint8(math.Round(r * 255.0))
			rgba[off+1] = uint8(math.Round(g * 255.0))
			rgba[off+2] = uint8(math.Round(b * 255.0))
			rgba[off+3] = 255
		}
	}

	if workers == 1 {
		for y := 0; y < h; y++ {
			renderRow(y)
		}
	} else {
		rowCh := make(chan int, h)
		for y := 0; y < h; y++ {
			rowCh <- y
		}
		close(rowCh)
		var wg sync.WaitGroup
		if workers > h {
			workers = h
		}
		wg.Add(workers)
		for wi := 0; wi < workers; wi++ {
			go func() {
				defer wg.Done()
				for y := range rowCh {
					renderRow(y)
				}
			}()
		}
		wg.Wait()
	}

	return &pngx.Image{
		Width:  w,
		Height: h,
		RGBA:   rgba,
	}, nil
}

func pixelSeed(base uint64, x, y, s int) uint64 {
	z := base ^ (uint64(x+1) * 0x9e3779b97f4a7c15) ^ (uint64(y+1) * 0xbf58476d1ce4e5b9) ^ (uint64(s+1) * 0x94d049bb133111eb)
	if z == 0 {
		z = 0x517cc1b727220a95
	}
	return z
}

func rngFloat(rng *logx.SplitMix64) float64 {
	return float64(rng.NextUint64()>>11) / float64(uint64(1)<<53)
}

func clampGamma(c float64) float64 {
	if c <= 0 || math.IsNaN(c) {
		return 0
	}
	if c >= 1 {
		return 1
	}
	return math.Sqrt(c)
}

func (sc *Scene) intersectAll(r Ray, tMin, tMax float64) (Hit, bool) {
	bestT := tMax
	var best Hit
	found := false

	if sc.BVH != nil {
		if h, ok := sc.BVH.Intersect(r, tMin, bestT); ok {
			bestT = h.T
			best = h
			found = true
		}
	}
	for _, pl := range sc.Planes {
		denom := pl.Normal.Dot(r.Dir)
		if math.Abs(denom) < 1e-8 {
			continue
		}
		t := pl.Point.Sub(r.Origin).Dot(pl.Normal) / denom
		if t > tMin && t < bestT {
			bestT = t
			n := pl.Normal
			front := denom < 0
			if !front {
				n = n.Neg()
			}
			best = Hit{
				T:         t,
				Point:     r.At(t),
				Normal:    n,
				FrontFace: front,
				MatID:     pl.MatID,
			}
			found = true
		}
	}
	return best, found
}

func (sc *Scene) occluded(r Ray, tMin, tMax float64) bool {
	if sc.BVH != nil && sc.BVH.IntersectAny(r, tMin, tMax) {
		return true
	}
	for _, pl := range sc.Planes {
		denom := pl.Normal.Dot(r.Dir)
		if math.Abs(denom) < 1e-8 {
			continue
		}
		t := pl.Point.Sub(r.Origin).Dot(pl.Normal) / denom
		if t > tMin && t < tMax {
			return true
		}
	}
	return false
}

func (sc *Scene) traceRay(ray Ray, depth int, rng *logx.SplitMix64) Vec3 {
	if depth <= 0 {
		return Vec3{}
	}
	hit, ok := sc.intersectAll(ray, 1e-4, 1e18)
	if !ok {
		return sc.Background
	}

	mat := sc.Materials[hit.MatID]
	const rayEps = 1e-4

	switch mat.Kind {
	case MatLambertian:
		var direct Vec3
		origin := hit.Point.Add(hit.Normal.Mul(rayEps))
		for _, l := range sc.Lights {
			lPos := l.Pos
			if l.Radius > 0 {
				lPos = lPos.Add(randomInUnitSphere(rng).Mul(l.Radius))
			}
			toLight := lPos.Sub(origin)
			distSq := toLight.LenSq()
			if distSq < 1e-12 {
				continue
			}
			dist := math.Sqrt(distSq)
			lDir := toLight.Div(dist)
			cosI := hit.Normal.Dot(lDir)
			if cosI <= 0 {
				continue
			}
			shadowRay := NewRay(origin, lDir)
			if !sc.occluded(shadowRay, 1e-4, dist-1e-4) {
				atten := 1.0 / math.Max(1.0, distSq)
				contrib := mat.Albedo.MulVec(l.Color).Mul(cosI * atten / math.Pi)
				direct = direct.Add(contrib)
			}
		}
		scatterDir := hit.Normal.Add(randomUnitVec(rng))
		if scatterDir.LenSq() < 1e-12 {
			scatterDir = hit.Normal
		} else {
			scatterDir = scatterDir.Unit()
		}
		indirect := mat.Albedo.MulVec(sc.traceRay(NewRay(origin, scatterDir), depth-1, rng))
		return direct.Add(indirect)

	case MatMetal:
		refl := Reflect(ray.Dir, hit.Normal)
		if mat.Fuzz > 0 {
			refl = refl.Add(randomInUnitSphere(rng).Mul(mat.Fuzz))
		}
		if refl.Dot(hit.Normal) <= 0 {
			return Vec3{}
		}
		origin := hit.Point.Add(hit.Normal.Mul(rayEps))
		return mat.Albedo.MulVec(sc.traceRay(NewRay(origin, refl.Unit()), depth-1, rng))

	case MatDielectric:
		eta := mat.IOR
		if hit.FrontFace {
			eta = 1.0 / mat.IOR
		}
		unitDir := ray.Dir.Unit()
		cosTheta := math.Min(unitDir.Neg().Dot(hit.Normal), 1.0)
		sinTheta := math.Sqrt(math.Max(0.0, 1.0-cosTheta*cosTheta))
		r0 := (1.0 - eta) / (1.0 + eta)
		r0 = r0 * r0
		schlick := r0 + (1.0-r0)*math.Pow(1.0-cosTheta, 5.0)
		var dir Vec3
		var origin Vec3
		if eta*sinTheta > 1.0 || schlick > rngFloat(rng) {
			dir = Reflect(unitDir, hit.Normal)
			origin = hit.Point.Add(hit.Normal.Mul(rayEps))
		} else {
			dir = Refract(unitDir, hit.Normal, eta)
			origin = hit.Point.Sub(hit.Normal.Mul(rayEps))
		}
		return mat.Albedo.MulVec(sc.traceRay(NewRay(origin, dir.Unit()), depth-1, rng))
	}
	return Vec3{}
}

func randomInUnitSphere(rng *logx.SplitMix64) Vec3 {
	for i := 0; i < 16; i++ {
		p := Vec3{
			rngFloat(rng)*2.0 - 1.0,
			rngFloat(rng)*2.0 - 1.0,
			rngFloat(rng)*2.0 - 1.0,
		}
		if p.LenSq() < 1.0 {
			return p
		}
	}
	return Vec3{0, 1, 0}
}

func randomUnitVec(rng *logx.SplitMix64) Vec3 {
	z := rngFloat(rng)*2.0 - 1.0
	a := rngFloat(rng) * 2.0 * math.Pi
	r := math.Sqrt(math.Max(0.0, 1.0-z*z))
	return Vec3{r * math.Cos(a), r * math.Sin(a), z}
}
