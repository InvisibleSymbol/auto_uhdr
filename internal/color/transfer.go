package color

import "math"

// Transfer is a named opto-electronic transfer function pair. Encode maps linear
// light to the space's non-linear encoding (the OETF); Decode inverts it (the
// EOTF). Both are exact mutual inverses over the whole real line — see the package
// documentation on extended range.
//
// The pair is carried as function values rather than an enum so a caller can hold
// on to one without re-dispatching per pixel:
//
//	tf := space.Transfer()
//	for i := range pix {
//		lin[i] = tf.Decode(pix[i])
//	}
type Transfer struct {
	Name   string
	Encode func(float32) float32 // linear -> encoded
	Decode func(float32) float32 // encoded -> linear
}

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

// AdobeRGBGamma is the exponent Adobe RGB (1998) specifies: 563/256 exactly, not
// the 2.2 it is usually described as. Adobe's own specification writes the value as
// 2 51/256; the difference from 2.2 is worth ~0.5% at mid-grey, which is small but
// systematic, so the exact rational is used.
const AdobeRGBGamma = 563.0 / 256.0 // 2.19921875

// AdobeRGBEncode applies the Adobe RGB (1998) OETF: a pure power function with no
// linear toe. Negative inputs are handled by odd (sign-symmetric) extension,
// v -> -|v|^(1/gamma), which keeps the function monotone and an exact inverse of
// [AdobeRGBDecode]; a bare math.Pow would return NaN there.
func AdobeRGBEncode(v float32) float32 { return gammaEncode(v, AdobeRGBGamma) }

// AdobeRGBDecode applies the Adobe RGB (1998) EOTF, the exact inverse of
// [AdobeRGBEncode].
func AdobeRGBDecode(v float32) float32 { return gammaDecode(v, AdobeRGBGamma) }

// GammaEncode applies a pure power-law OETF with the given display gamma, using odd
// extension for negative inputs. gamma must be positive; a non-positive gamma is
// treated as 1 (identity) rather than producing infinities.
func GammaEncode(v float32, gamma float64) float32 { return gammaEncode(v, gamma) }

// GammaDecode applies a pure power-law EOTF with the given display gamma, the exact
// inverse of [GammaEncode].
func GammaDecode(v float32, gamma float64) float32 { return gammaDecode(v, gamma) }

func gammaEncode(v float32, gamma float64) float32 {
	if gamma <= 0 {
		return v
	}
	x := float64(v)
	if x < 0 {
		return float32(-math.Pow(-x, 1/gamma))
	}
	return float32(math.Pow(x, 1/gamma))
}

func gammaDecode(v float32, gamma float64) float32 {
	if gamma <= 0 {
		return v
	}
	x := float64(v)
	if x < 0 {
		return float32(-math.Pow(-x, gamma))
	}
	return float32(math.Pow(x, gamma))
}

// BT.2020 OETF constants. Rec. ITU-R BT.2020-2 tabulates the rounded pairs
// (1.099, 0.018) for 10-bit and (1.0993, 0.0181) for 12-bit systems, and gives
// these exact values as the underlying curve. The exact pair is used because it is
// the one for which the linear and power segments meet with matching value AND
// matching slope; the rounded pairs leave a small kink at the knee, which would
// make the round trip inexact right where shadow detail lives.
const (
	bt2020Alpha = 1.09929682680944
	bt2020Beta  = 0.018053968510807
	bt2020Slope = 4.5
)

// BT2020Encode applies the BT.2020 OETF (the BT.709 curve at full precision).
// The input is not clamped: below the knee the linear segment continues into the
// negatives, above 1 the power segment keeps rising.
//
// This is the SDR transfer function of Rec. 2020. It is NOT PQ (SMPTE ST 2084) or
// HLG; a BT.2020 container carrying HDR transfer-coded video needs a different
// curve, which this package does not currently model.
func BT2020Encode(v float32) float32 {
	x := float64(v)
	if x < bt2020Beta {
		return float32(bt2020Slope * x)
	}
	return float32(bt2020Alpha*math.Pow(x, 0.45) - (bt2020Alpha - 1))
}

// BT2020Decode applies the BT.2020 EOTF, the exact inverse of [BT2020Encode].
func BT2020Decode(v float32) float32 {
	x := float64(v)
	if x < bt2020Slope*bt2020Beta {
		return float32(x / bt2020Slope)
	}
	return float32(math.Pow((x+(bt2020Alpha-1))/bt2020Alpha, 1/0.45))
}

// LinearEncode and LinearDecode are the identity, for spaces (and test fixtures)
// whose data is already linear.
func LinearEncode(v float32) float32 { return v }

// LinearDecode is the identity; see [LinearEncode].
func LinearDecode(v float32) float32 { return v }

var (
	transferSRGB     = Transfer{Name: "sRGB", Encode: SRGBEncode, Decode: SRGBDecode}
	transferAdobeRGB = Transfer{Name: "gamma 2.19921875", Encode: AdobeRGBEncode, Decode: AdobeRGBDecode}
	transferBT2020   = Transfer{Name: "BT.2020", Encode: BT2020Encode, Decode: BT2020Decode}
	transferLinear   = Transfer{Name: "linear", Encode: LinearEncode, Decode: LinearDecode}
)
