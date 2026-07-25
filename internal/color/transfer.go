// Package color provides transfer-function and (later) primaries helpers.
//
// [SRGBEncode] and [SRGBDecode] are exact mutual inverses over the whole real line, not
// only over [0,1]. imaging.Image documents an extended range (values above 1.0 for the
// HDR stage), so clamping inside the transfer function would silently destroy the very
// headroom the pipeline carries: it is the 8-bit quantization step that clamps, not the
// OETF. Both functions therefore extend their own two segments — linear below the
// 0.0031308/0.04045 knee (so negatives stay negative), power above it (so highlights
// above 1.0 keep encoding monotonically).
package color

import "math"

// SRGBEncode applies the sRGB OETF (linear -> non-linear display). The input is NOT
// clamped: v < 0 continues down the linear segment and v > 1 continues up the power
// segment, making this the exact inverse of [SRGBDecode] for every finite input.
func SRGBEncode(v float32) float32 {
	x := float64(v)
	if x <= 0.0031308 {
		return float32(12.92 * x)
	}
	return float32(1.055*math.Pow(x, 1.0/2.4) - 0.055)
}

// SRGBDecode applies the sRGB EOTF (non-linear display -> linear). The input is NOT
// clamped: it is the exact inverse of [SRGBEncode] for every finite input.
func SRGBDecode(v float32) float32 {
	x := float64(v)
	if x <= 0.04045 {
		return float32(x / 12.92)
	}
	return float32(math.Pow((x+0.055)/1.055, 2.4))
}
