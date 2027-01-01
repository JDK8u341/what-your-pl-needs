package rayx

import "math"

// Vec3 is a stack-allocated 3D vector.
type Vec3 struct {
	X, Y, Z float64
}

func (v Vec3) Add(o Vec3) Vec3 { return Vec3{v.X + o.X, v.Y + o.Y, v.Z + o.Z} }
func (v Vec3) Sub(o Vec3) Vec3 { return Vec3{v.X - o.X, v.Y - o.Y, v.Z - o.Z} }
func (v Vec3) Mul(s float64) Vec3 {
	return Vec3{v.X * s, v.Y * s, v.Z * s}
}
func (v Vec3) MulVec(o Vec3) Vec3 {
	return Vec3{v.X * o.X, v.Y * o.Y, v.Z * o.Z}
}
func (v Vec3) Div(s float64) Vec3 {
	inv := 1.0 / s
	return Vec3{v.X * inv, v.Y * inv, v.Z * inv}
}
func (v Vec3) Dot(o Vec3) float64 {
	return v.X*o.X + v.Y*o.Y + v.Z*o.Z
}
func (v Vec3) Cross(o Vec3) Vec3 {
	return Vec3{
		v.Y*o.Z - v.Z*o.Y,
		v.Z*o.X - v.X*o.Z,
		v.X*o.Y - v.Y*o.X,
	}
}
func (v Vec3) LenSq() float64 { return v.X*v.X + v.Y*v.Y + v.Z*v.Z }
func (v Vec3) Len() float64   { return math.Sqrt(v.LenSq()) }
func (v Vec3) Unit() Vec3 {
	l := v.Len()
	if l < 1e-12 {
		return Vec3{}
	}
	return v.Div(l)
}
func (v Vec3) Neg() Vec3 { return Vec3{-v.X, -v.Y, -v.Z} }

func (v Vec3) At(axis int) float64 {
	switch axis {
	case 0:
		return v.X
	case 1:
		return v.Y
	default:
		return v.Z
	}
}

func Reflect(v, n Vec3) Vec3 {
	return v.Sub(n.Mul(2.0 * v.Dot(n)))
}

func Refract(uv, n Vec3, etaiOverEtat float64) Vec3 {
	cosTheta := math.Min(uv.Neg().Dot(n), 1.0)
	rOutPerp := uv.Add(n.Mul(cosTheta)).Mul(etaiOverEtat)
	rOutParallel := n.Mul(-math.Sqrt(math.Abs(1.0 - rOutPerp.LenSq())))
	return rOutPerp.Add(rOutParallel)
}

// Ray represents a 3D ray with precomputed inverse direction for fast slab tests.
type Ray struct {
	Origin Vec3
	Dir    Vec3
	InvDir Vec3
}

func NewRay(origin, dir Vec3) Ray {
	safeInv := func(d float64) float64 {
		if math.Abs(d) < 1e-12 {
			if d < 0 {
				return -1e12
			}
			return 1e12
		}
		return 1.0 / d
	}
	return Ray{
		Origin: origin,
		Dir:    dir,
		InvDir: Vec3{safeInv(dir.X), safeInv(dir.Y), safeInv(dir.Z)},
	}
}

func (r Ray) At(t float64) Vec3 {
	return r.Origin.Add(r.Dir.Mul(t))
}

// AABB is an axis-aligned bounding box.
type AABB struct {
	Min Vec3
	Max Vec3
}

func EmptyAABB() AABB {
	inf := math.Inf(1)
	ninf := math.Inf(-1)
	return AABB{Min: Vec3{inf, inf, inf}, Max: Vec3{ninf, ninf, ninf}}
}

func (b AABB) ExpandPoint(p Vec3) AABB {
	return AABB{
		Min: Vec3{math.Min(b.Min.X, p.X), math.Min(b.Min.Y, p.Y), math.Min(b.Min.Z, p.Z)},
		Max: Vec3{math.Max(b.Max.X, p.X), math.Max(b.Max.Y, p.Y), math.Max(b.Max.Z, p.Z)},
	}
}

func (b AABB) Union(o AABB) AABB {
	return AABB{
		Min: Vec3{math.Min(b.Min.X, o.Min.X), math.Min(b.Min.Y, o.Min.Y), math.Min(b.Min.Z, o.Min.Z)},
		Max: Vec3{math.Max(b.Max.X, o.Max.X), math.Max(b.Max.Y, o.Max.Y), math.Max(b.Max.Z, o.Max.Z)},
	}
}

func (b AABB) SurfaceArea() float64 {
	dx := b.Max.X - b.Min.X
	dy := b.Max.Y - b.Min.Y
	dz := b.Max.Z - b.Min.Z
	if dx < 0 || dy < 0 || dz < 0 {
		return 0
	}
	return 2.0 * (dx*dy + dy*dz + dz*dx)
}

func (b AABB) Extent(axis int) float64 {
	switch axis {
	case 0:
		return b.Max.X - b.Min.X
	case 1:
		return b.Max.Y - b.Min.Y
	default:
		return b.Max.Z - b.Min.Z
	}
}

// HitSlab performs branch-minimized IEEE-754 slab AABB intersection.
func (b AABB) HitSlab(r Ray, tMin, tMax float64) bool {
	tx1 := (b.Min.X - r.Origin.X) * r.InvDir.X
	tx2 := (b.Max.X - r.Origin.X) * r.InvDir.X
	t0 := math.Min(tx1, tx2)
	t1 := math.Max(tx1, tx2)
	if t0 > tMin {
		tMin = t0
	}
	if t1 < tMax {
		tMax = t1
	}
	if tMax < tMin {
		return false
	}

	ty1 := (b.Min.Y - r.Origin.Y) * r.InvDir.Y
	ty2 := (b.Max.Y - r.Origin.Y) * r.InvDir.Y
	t0 = math.Min(ty1, ty2)
	t1 = math.Max(ty1, ty2)
	if t0 > tMin {
		tMin = t0
	}
	if t1 < tMax {
		tMax = t1
	}
	if tMax < tMin {
		return false
	}

	tz1 := (b.Min.Z - r.Origin.Z) * r.InvDir.Z
	tz2 := (b.Max.Z - r.Origin.Z) * r.InvDir.Z
	t0 = math.Min(tz1, tz2)
	t1 = math.Max(tz1, tz2)
	if t0 > tMin {
		tMin = t0
	}
	if t1 < tMax {
		tMax = t1
	}
	return tMax >= tMin
}
