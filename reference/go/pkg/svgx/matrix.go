package svgx

import "math"

// Matrix2D represents a 2D affine transform matrix:
// [ A  C  E ]
// [ B  D  F ]
// [ 0  0  1 ]
// x' = A*x + C*y + E, y' = B*x + D*y + F.
type Matrix2D struct {
	A, B, C, D, E, F float64
}

// IdentityMatrix returns the identity 2D affine matrix.
func IdentityMatrix() Matrix2D {
	return Matrix2D{A: 1, D: 1}
}

// Mul returns m * o (applying o first, then m).
func (m Matrix2D) Mul(o Matrix2D) Matrix2D {
	return Matrix2D{
		A: m.A*o.A + m.C*o.B,
		B: m.B*o.A + m.D*o.B,
		C: m.A*o.C + m.C*o.D,
		D: m.B*o.C + m.D*o.D,
		E: m.A*o.E + m.C*o.F + m.E,
		F: m.B*o.E + m.D*o.F + m.F,
	}
}

// TransformPoint applies m to (x, y).
func (m Matrix2D) TransformPoint(x, y float64) (float64, float64) {
	return m.A*x + m.C*y + m.E, m.B*x + m.D*y + m.F
}

// Translate returns a translation matrix.
func Translate(tx, ty float64) Matrix2D {
	return Matrix2D{A: 1, D: 1, E: tx, F: ty}
}

// Scale returns a scaling matrix.
func Scale(sx, sy float64) Matrix2D {
	return Matrix2D{A: sx, D: sy}
}

// Rotate returns a rotation matrix by deg degrees around the origin.
func Rotate(deg float64) Matrix2D {
	rad := deg * math.Pi / 180.0
	c := math.Cos(rad)
	s := math.Sin(rad)
	return Matrix2D{A: c, B: s, C: -s, D: c}
}

// RotateAround returns a rotation matrix by deg degrees around (cx, cy).
func RotateAround(deg, cx, cy float64) Matrix2D {
	return Translate(cx, cy).Mul(Rotate(deg)).Mul(Translate(-cx, -cy))
}

// SkewX returns a horizontal skew matrix by deg degrees.
func SkewX(deg float64) Matrix2D {
	return Matrix2D{A: 1, C: math.Tan(deg * math.Pi / 180.0), D: 1}
}

// SkewY returns a vertical skew matrix by deg degrees.
func SkewY(deg float64) Matrix2D {
	return Matrix2D{A: 1, B: math.Tan(deg * math.Pi / 180.0), D: 1}
}

// Det returns the determinant of the linear part.
func (m Matrix2D) Det() float64 {
	return m.A*m.D - m.B*m.C
}

// Invert returns the inverse matrix and true if invertible.
func (m Matrix2D) Invert() (Matrix2D, bool) {
	det := m.Det()
	if math.Abs(det) < 1e-12 {
		return Matrix2D{}, false
	}
	inv := 1.0 / det
	return Matrix2D{
		A: m.D * inv,
		B: -m.B * inv,
		C: -m.C * inv,
		D: m.A * inv,
		E: (m.C*m.F - m.D*m.E) * inv,
		F: (m.B*m.E - m.A*m.F) * inv,
	}, true
}
