package sonylens

import (
	"math"

	"github.com/invis/arw2uhdr/internal/imaging"
)

// Correction scale factors (reverse-engineered, validated against RX100M7 JPEGs).
const (
	distScale = 1.0 / 16384.0   // 2^-14, distortion knots
	caScale   = 1.0 / 2097152.0 // 2^-21, chromatic-aberration knots

	// vignScale is 2^-13, the scale the vignetting knots use. They do not scale a
	// factor linearly the way the distortion and CA knots do; see vignetteGain.
	vignScale = 1.0 / 8192.0
)

// vignetteGain converts a vignetting knot (tag 0x7032) into the brightness gain that
// undoes the lens falloff at that radius.
//
// darktable (src/iop/lens.cc, _init_coeffs_md_v1, CORRECTION_TYPE_SONY) reads the
// knot as a transmission
//
//	t = (2^(0.5 - 2^(v*2^-13 - 1)))^2
//
// — the outer square is its "use the square of the correction factor" step — and
// then divides the pixel by t. A knot of 0 gives t = 1 (no correction), and the
// largest knot in the samples, 6994, gives t = 0.5715: a corner 0.81 stops down.
// Warp multiplies rather than divides, so the gain wanted here is 1/t, which the
// exponents collapse to exactly
//
//	1/t = 2^(2^(v*2^-13) - 1)
//
// The direction is worth stating outright because it is easy to invert: knots are
// non-negative and grow towards the corner, t shrinks there, and the gain is above
// 1 — the correction *brightens* the corners.
//
// The previous reading, 1 + v*2^-14, was a guess that happened to point the right
// way but understated the correction by 0.10-0.29 stops at the corner.
func vignetteGain(v int16) float64 {
	return math.Exp2(math.Exp2(float64(v)*vignScale) - 1)
}

// WarpConfig controls the geometric (and optional photometric) correction.
type WarpConfig struct {
	// CropScale multiplies the radial displacement field. 1.0 reproduces the
	// RX100M7 camera JPEG (validated crop factor ≈ 0.995–1.0; the camera applies
	// the distortion curve with essentially no extra autoscale).
	CropScale float64
	// ApplyCA enables per-channel lateral chromatic-aberration correction.
	ApplyCA bool
	// ApplyVignetting enables radial brightness (vignetting) correction from the
	// embedded profile (tag 0x7032, via vignetteGain).
	//
	// It is off by default and the default pipeline never sets it, because against a
	// camera JPEG it double-corrects: the camera already compensates the falloff
	// before it writes the raw, so a decoded ARW and its own JPEG have the same
	// radial brightness to begin with. Measured on the seven samples, with the JPEG
	// tone curve controlled for by comparing equal-luminance pixels,
	// log2(jpegLinear/raw) is flat to within 0.01-0.07 stops out to r=0.95, while
	// this correction adds +0.43 to +0.81 stops at the corner.
	//
	// It stays available for a caller whose base image is not the camera JPEG — an
	// externally rendered SDR base, say — and so has not had the falloff removed.
	ApplyVignetting bool
}

// DefaultWarp returns the validated defaults: distortion + CA, no vignetting.
func DefaultWarp() WarpConfig { return WarpConfig{CropScale: 1.0, ApplyCA: true} }

// knotSpline builds a spline of f(knot) over normalized radius [0,1], with knots
// equi-spaced from center (r=0) to corner (r=1). Returns nil for no knots.
//
// Knot i sits at i/(n-1), so the last knot lands exactly on the corner, where Warp
// normalizes radius by the half-diagonal. Both choices were re-measured against the
// camera JPEGs on seven frames spanning 9-72mm, as the residual after a best-fit
// affine (which absorbs any global scale, so only curve shape survives):
//
//	knot offset  -0.25   0.00   +0.25   +0.50    radius scale  0.96   1.00   1.04
//	9mm  p50 px   2.73   0.18    2.21    3.58                  4.37   0.18   4.69
//	72mm p50 px   2.19   0.13    2.02    2.75                  2.17   0.13   2.41
//
// Both are sharp optima: every neighbouring value is an order of magnitude worse.
// This is worth stating because darktable places Sony knots at (i+0.5)/(nc-1)
// instead (src/iop/lens.cc, _init_coeffs_md_v1) -- that is the +0.50 column, and it
// is wrong for this body. Consistently, darktable rejects these files outright: its
// validator (src/common/exif.cc) requires nc == vignCount, and the RX100M7A writes
// 11 distortion knots against 16 vignetting knots.
//
// Choice of interpolant barely matters by comparison: swapping the cubic for a linear
// spline moves p50 by at most 0.02 px on any of the seven frames.
func knotSpline(knots []int16, f func(int16) float64) *cubicSpline {
	n := len(knots)
	if n == 0 {
		return nil
	}
	xs := make([]float64, n)
	ys := make([]float64, n)
	for i := range n {
		if n > 1 {
			xs[i] = float64(i) / float64(n-1)
		}
		ys[i] = f(knots[i])
	}
	return newCubicSpline(xs, ys)
}

// factorSpline is knotSpline for the knots that scale a factor linearly: distortion
// and chromatic aberration.
func factorSpline(knots []int16, scale float64) *cubicSpline {
	return knotSpline(knots, func(v int16) float64 { return 1.0 + float64(v)*scale })
}

// Warp applies the Sony embedded distortion (and optional lateral-CA and
// vignetting) correction to src, producing an image geometrically aligned to the
// camera JPEG. The output has the same dimensions as src. Radius is normalized to
// the half-diagonal.
func Warp(src *imaging.Image, cp *CorrParams, cfg WarpConfig) *imaging.Image {
	if cp == nil {
		cp = &CorrParams{}
	}
	W, H := src.W, src.H
	cx := float64(W-1) / 2.0
	cy := float64(H-1) / 2.0
	rmax := math.Hypot(float64(W)/2.0, float64(H)/2.0)
	cs := cfg.CropScale
	if cs == 0 {
		cs = 1.0
	}

	// factorSpline returns nil for an empty knot slice, so the flags below are derived
	// from the splines themselves rather than from the Has* bits: a profile that sets
	// HasCA or HasVignetting but carries no knots must not enter a correction path with
	// a nil spline. (It used to, and the resulting nil deref happened inside a
	// ParallelBands goroutine where the caller could not recover from it.)
	dsp := factorSpline(cp.Distortion, distScale)
	var rsp, bsp *cubicSpline
	if cfg.ApplyCA && cp.HasCA && len(cp.CARed) == len(cp.CABlue) {
		rsp = factorSpline(cp.CARed, caScale)
		bsp = factorSpline(cp.CABlue, caScale)
	}
	useCA := rsp != nil && bsp != nil

	var vsp *cubicSpline
	if cfg.ApplyVignetting && cp.HasVignetting {
		vsp = knotSpline(cp.Vignetting, vignetteGain)
	}
	useVign := vsp != nil

	dst := imaging.New(W, H)
	imaging.ParallelRows(H, func(yy0, yy1 int) {
		for y := yy0; y < yy1; y++ {
			ddy := float64(y) - cy
			for x := range W {
				ddx := float64(x) - cx
				r := min(math.Hypot(ddx, ddy)/rmax, 1)
				gd := cs
				if dsp != nil {
					gd *= dsp.eval(r)
				}

				var rr, g, bb float32
				if useCA {
					// Green: distortion only. Red/Blue: distortion × per-channel CA factor.
					_, g, _ = src.SampleBilinear(cx+ddx*gd, cy+ddy*gd)
					fr := gd * rsp.eval(r)
					fb := gd * bsp.eval(r)
					rr, _, _ = src.SampleBilinear(cx+ddx*fr, cy+ddy*fr)
					_, _, bb = src.SampleBilinear(cx+ddx*fb, cy+ddy*fb)
				} else {
					rr, g, bb = src.SampleBilinear(cx+ddx*gd, cy+ddy*gd)
				}

				if useVign {
					vg := float32(vsp.eval(r))
					rr, g, bb = rr*vg, g*vg, bb*vg
				}
				dst.Set(x, y, rr, g, bb)
			}
		}
	})
	return dst
}
