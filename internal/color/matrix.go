package color

import (
	"fmt"
	"math"
)

// Chromaticity is a CIE 1931 xy chromaticity coordinate. It fixes a hue and
// saturation but says nothing about brightness, which is what makes it the right
// way to write down a colour space's primaries and white point.
type Chromaticity struct{ X, Y float64 }

// XYZ is a CIE 1931 tristimulus triple. Throughout this package Y carries
// relative luminance, normalised so a space's white point has Y == 1.
type XYZ struct{ X, Y, Z float64 }

// XYZ converts a chromaticity to a tristimulus triple normalised to Y == 1. It is
// undefined for c.Y == 0 (a chromaticity on the alychne, which no real primary has).
func (c Chromaticity) XYZ() XYZ {
	if c.Y == 0 {
		return XYZ{}
	}
	return XYZ{X: c.X / c.Y, Y: 1, Z: (1 - c.X - c.Y) / c.Y}
}

// Matrix3 is a row-major 3x3 matrix: m[row][col]. All colour transforms in this
// package are expressed as column-vector products, m * v.
type Matrix3 [3][3]float64

// Identity3 is the 3x3 identity matrix.
var Identity3 = Matrix3{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}

// Mul returns m*n (apply n first, then m).
func (m Matrix3) Mul(n Matrix3) Matrix3 {
	var out Matrix3
	for i := range 3 {
		for j := range 3 {
			var s float64
			for k := range 3 {
				s += m[i][k] * n[k][j]
			}
			out[i][j] = s
		}
	}
	return out
}

// Apply returns m * (r,g,b) as a column vector.
func (m Matrix3) Apply(r, g, b float64) (float64, float64, float64) {
	return m[0][0]*r + m[0][1]*g + m[0][2]*b,
		m[1][0]*r + m[1][1]*g + m[1][2]*b,
		m[2][0]*r + m[2][1]*g + m[2][2]*b
}

// ApplyXYZ returns m * v treating v as a column vector.
func (m Matrix3) ApplyXYZ(v XYZ) XYZ {
	x, y, z := m.Apply(v.X, v.Y, v.Z)
	return XYZ{x, y, z}
}

// Det returns the determinant of m.
func (m Matrix3) Det() float64 {
	return m[0][0]*(m[1][1]*m[2][2]-m[1][2]*m[2][1]) -
		m[0][1]*(m[1][0]*m[2][2]-m[1][2]*m[2][0]) +
		m[0][2]*(m[1][0]*m[2][1]-m[1][1]*m[2][0])
}

// Inverse returns the inverse of m. ok is false when m is singular (or so close to
// singular that the inverse would be meaningless), in which case the returned
// matrix is the identity so a caller that ignores ok degrades to a no-op rather
// than producing NaNs.
func (m Matrix3) Inverse() (inv Matrix3, ok bool) {
	d := m.Det()
	if d == 0 || math.IsNaN(d) || math.IsInf(d, 0) {
		return Identity3, false
	}
	id := 1 / d
	inv[0][0] = (m[1][1]*m[2][2] - m[1][2]*m[2][1]) * id
	inv[0][1] = (m[0][2]*m[2][1] - m[0][1]*m[2][2]) * id
	inv[0][2] = (m[0][1]*m[1][2] - m[0][2]*m[1][1]) * id
	inv[1][0] = (m[1][2]*m[2][0] - m[1][0]*m[2][2]) * id
	inv[1][1] = (m[0][0]*m[2][2] - m[0][2]*m[2][0]) * id
	inv[1][2] = (m[0][2]*m[1][0] - m[0][0]*m[1][2]) * id
	inv[2][0] = (m[1][0]*m[2][1] - m[1][1]*m[2][0]) * id
	inv[2][1] = (m[0][1]*m[2][0] - m[0][0]*m[2][1]) * id
	inv[2][2] = (m[0][0]*m[1][1] - m[0][1]*m[1][0]) * id
	return inv, true
}

// String renders m on one line, which keeps test failure output readable.
func (m Matrix3) String() string {
	return fmt.Sprintf("[[% .7f % .7f % .7f] [% .7f % .7f % .7f] [% .7f % .7f % .7f]]",
		m[0][0], m[0][1], m[0][2], m[1][0], m[1][1], m[1][2], m[2][0], m[2][1], m[2][2])
}

// MaxAbsDiff returns the largest absolute element-wise difference between m and n.
// It is the metric the matrix tests state their tolerances in.
func (m Matrix3) MaxAbsDiff(n Matrix3) float64 {
	var worst float64
	for i := range 3 {
		for j := range 3 {
			worst = math.Max(worst, math.Abs(m[i][j]-n[i][j]))
		}
	}
	return worst
}

// Primaries describes an additive RGB colour space's gamut: the CIE xy
// chromaticities of its three primaries and of the white it calls (1,1,1).
//
// Everything else in this package — the RGB-to-XYZ matrix, the cross-space
// conversion matrices and the luma weights — is derived from these four numbers
// pairs rather than transcribed from a table, so there is exactly one place a
// space's definition can be wrong.
type Primaries struct {
	R, G, B, White Chromaticity
}

// WhiteXYZ returns the white point as a tristimulus triple with Y == 1.
func (p Primaries) WhiteXYZ() XYZ { return p.White.XYZ() }

// RGBToXYZ derives the matrix taking linear RGB in this space to CIE XYZ, with
// the space's own white point (no chromatic adaptation).
//
// The construction is the standard one: the primaries' chromaticities give the
// direction of each column, and the three scale factors are chosen so that
// RGB (1,1,1) lands exactly on the white point.
func (p Primaries) RGBToXYZ() Matrix3 {
	r, g, b := p.R.XYZ(), p.G.XYZ(), p.B.XYZ()
	base := Matrix3{
		{r.X, g.X, b.X},
		{r.Y, g.Y, b.Y},
		{r.Z, g.Z, b.Z},
	}
	inv, ok := base.Inverse()
	if !ok {
		return Identity3 // degenerate primaries: collinear or duplicated
	}
	w := p.WhiteXYZ()
	sr, sg, sb := inv.Apply(w.X, w.Y, w.Z)
	return Matrix3{
		{sr * r.X, sg * g.X, sb * b.X},
		{sr * r.Y, sg * g.Y, sb * b.Y},
		{sr * r.Z, sg * g.Z, sb * b.Z},
	}
}

// XYZToRGB is the inverse of [Primaries.RGBToXYZ].
func (p Primaries) XYZToRGB() Matrix3 {
	inv, _ := p.RGBToXYZ().Inverse()
	return inv
}

// LumaWeights returns the relative-luminance coefficients (wR, wG, wB) for linear
// RGB expressed in this space's own primaries: Y = wR*R + wG*G + wB*B. They are
// the middle row of [Primaries.RGBToXYZ] and sum to 1 by construction.
//
// These are the numbers BT.709 publishes as 0.2126/0.7152/0.0722. Every other
// space has different ones, which is the whole reason for deriving rather than
// hardcoding them.
func (p Primaries) LumaWeights() [3]float64 {
	m := p.RGBToXYZ()
	return [3]float64{m[1][0], m[1][1], m[1][2]}
}

// bradford is the Bradford cone-response matrix (XYZ -> LMS-like cone space). It is
// the adaptation transform ICC profiles use for their 'chad' tag, so matching it
// here is what lets a profile's D50-adapted colorants be read back as the primaries
// the profile author actually meant.
var bradford = Matrix3{
	{0.8951, 0.2664, -0.1614},
	{-0.7502, 1.7135, 0.0367},
	{0.0389, -0.0685, 1.0296},
}

// Adapt returns the von Kries / Bradford chromatic-adaptation matrix taking XYZ
// values measured under the src white point to XYZ under dst. When the two white
// points are equal it is the identity to within float rounding.
//
// This matters for ICC: the profile connection space is fixed at D50, so a
// profile's rXYZ/gXYZ/bXYZ colorants are already adapted away from the display's
// real (usually D65) white and must be adapted back before their chromaticities
// mean anything.
func Adapt(src, dst XYZ) Matrix3 {
	s := bradford.ApplyXYZ(src)
	d := bradford.ApplyXYZ(dst)
	if s.X == 0 || s.Y == 0 || s.Z == 0 {
		return Identity3
	}
	scale := Matrix3{{d.X / s.X, 0, 0}, {0, d.Y / s.Y, 0}, {0, 0, d.Z / s.Z}}
	inv, ok := bradford.Inverse()
	if !ok {
		return Identity3
	}
	return inv.Mul(scale).Mul(bradford)
}

// D50 is the ICC profile connection space illuminant, as the ICC spec encodes it
// (0.9642, 1.0, 0.8249 in s15Fixed16 XYZ). Its chromaticity is approximately
// (0.3457, 0.3585); the tristimulus form is used directly because the ICC
// encoding, not the chromaticity, is what profiles are built against.
var D50 = XYZ{X: 0.9642, Y: 1.0, Z: 0.8249}

// D65 is the CIE D65 illuminant at the chromaticity BT.709, Display P3, Adobe RGB
// and BT.2020 all specify: (0.3127, 0.3290).
var D65 = Chromaticity{X: 0.3127, Y: 0.3290}

// ToXYZD50 returns the matrix taking linear RGB in p to Bradford-adapted D50 XYZ,
// which is exactly the transform an ICC matrix/TRC profile stores in its
// rXYZ/gXYZ/bXYZ colorant tags.
func (p Primaries) ToXYZD50() Matrix3 {
	return Adapt(p.WhiteXYZ(), D50).Mul(p.RGBToXYZ())
}

// PrimariesFromColorants recovers the primaries of a matrix/TRC ICC profile from
// its D50-adapted colorants and its media white point. The colorants are adapted
// back to white before their chromaticities are read, so the result is comparable
// with the published xy values of a real space.
//
// A zero or non-positive white luminance falls back to the ICC D50 illuminant,
// because a profile whose wtpt is missing is by definition D50-referred.
func PrimariesFromColorants(r, g, b, white XYZ) Primaries {
	if white.Y <= 0 {
		white = D50
	}
	back := Adapt(D50, white)
	rr, gg, bb := back.ApplyXYZ(r), back.ApplyXYZ(g), back.ApplyXYZ(b)
	return Primaries{
		R:     chromaOf(rr),
		G:     chromaOf(gg),
		B:     chromaOf(bb),
		White: chromaOf(white),
	}
}

// Chromaticity projects a tristimulus triple onto the CIE xy plane, discarding
// its luminance. A triple summing to zero — a black, or a zeroed colorant tag —
// has no chromaticity, and returns the zero Chromaticity rather than a NaN, so a
// caller comparing it against a known space gets a definite mismatch instead of a
// comparison that is false against everything including itself.
func (v XYZ) Chromaticity() Chromaticity { return chromaOf(v) }

// chromaOf projects a tristimulus triple onto the CIE xy plane.
func chromaOf(v XYZ) Chromaticity {
	sum := v.X + v.Y + v.Z
	if sum == 0 {
		return Chromaticity{}
	}
	return Chromaticity{X: v.X / sum, Y: v.Y / sum}
}

// MaxChromaDelta returns the largest Euclidean xy distance between the
// corresponding primaries (and white points) of p and q. It is the single number
// the ICC nearest-space matcher thresholds on, so it is defined here next to the
// geometry it measures rather than in the matcher.
func (p Primaries) MaxChromaDelta(q Primaries) float64 {
	d := func(a, b Chromaticity) float64 { return math.Hypot(a.X-b.X, a.Y-b.Y) }
	return math.Max(
		math.Max(d(p.R, q.R), d(p.G, q.G)),
		math.Max(d(p.B, q.B), d(p.White, q.White)),
	)
}
