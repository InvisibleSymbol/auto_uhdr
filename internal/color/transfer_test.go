package color

import (
	"math"
	"testing"
)

func TestSRGBAnchors(t *testing.T) {
	if SRGBEncode(0) != 0 || SRGBEncode(1) != 1 {
		t.Error("encode endpoints must map 0->0, 1->1")
	}
	if SRGBDecode(0) != 0 {
		t.Error("decode(0) must be 0")
	}
	// linear segment slope near black
	if got := SRGBEncode(0.001); math.Abs(float64(got)-12.92*0.001) > 1e-6 {
		t.Errorf("low-end slope wrong: %v", got)
	}
	// mid-gray sanity: 0.5 linear encodes to ~0.735
	if got := SRGBEncode(0.5); math.Abs(float64(got)-0.735) > 2e-3 {
		t.Errorf("encode(0.5)=%v want ~0.735", got)
	}
}

func TestSRGBRoundTrip(t *testing.T) {
	var maxErr float64
	for i := range 1001 {
		v := float32(i) / 1000
		back := SRGBDecode(SRGBEncode(v))
		if d := math.Abs(float64(back - v)); d > maxErr {
			maxErr = d
		}
	}
	if maxErr > 1e-4 {
		t.Errorf("sRGB round-trip maxErr=%v", maxErr)
	}
}

// SRGBEncode used to clamp its input to [0,1] while SRGBDecode did not, even though
// imaging.Image documents an extended range. The two must be exact mutual inverses over
// that whole range: with the clamp, SRGBDecode(SRGBEncode(4)) came back as 1 (error 3.0)
// and SRGBDecode(SRGBEncode(-0.5)) as 0 (error 0.5).
func TestSRGBExtendedRangeRoundTrip(t *testing.T) {
	// float32 has ~7 decimal digits; the tolerance is relative so it holds at v=8 too.
	const relTol = 1e-6
	var worst float64
	for _, v := range []float32{-8, -4, -1.5, -0.5, -0.05, -0.003, -1e-6, 0, 1e-6, 0.003,
		0.05, 0.5, 0.9, 1, 1.0001, 1.5, 2, 4, 8, 64} {
		// linear -> encoded -> linear
		back := SRGBDecode(SRGBEncode(v))
		rel := math.Abs(float64(back-v)) / math.Max(math.Abs(float64(v)), 1e-3)
		if rel > relTol {
			t.Errorf("Decode(Encode(%v)) = %v, want %v (rel err %g > %g)", v, back, v, rel, relTol)
		}
		worst = math.Max(worst, rel)
		// encoded -> linear -> encoded
		fwd := SRGBEncode(SRGBDecode(v))
		rel = math.Abs(float64(fwd-v)) / math.Max(math.Abs(float64(v)), 1e-3)
		if rel > relTol {
			t.Errorf("Encode(Decode(%v)) = %v, want %v (rel err %g > %g)", v, fwd, v, rel, relTol)
		}
		worst = math.Max(worst, rel)
	}
	t.Logf("worst relative round-trip error over [-8, 64]: %g", worst)
}

// Neither direction may clamp: an extended-range value must survive the transfer function
// so the caller, not the OETF, decides where to quantize.
func TestSRGBDoesNotClamp(t *testing.T) {
	if got := SRGBEncode(4); got <= 1 {
		t.Errorf("SRGBEncode(4) = %v; clamped to the display range, extended headroom lost", got)
	}
	if got := SRGBEncode(-0.5); got >= 0 {
		t.Errorf("SRGBEncode(-0.5) = %v; a negative linear value must stay negative", got)
	}
	if got := SRGBDecode(2); got <= 1 {
		t.Errorf("SRGBDecode(2) = %v; want > 1", got)
	}
	if got := SRGBDecode(-0.5); got >= 0 {
		t.Errorf("SRGBDecode(-0.5) = %v; want < 0", got)
	}
	// endpoints and the segment join must be untouched by the extension
	if SRGBEncode(0) != 0 || SRGBDecode(0) != 0 {
		t.Errorf("0 must map to 0 in both directions")
	}
	if d := math.Abs(float64(SRGBEncode(1)) - 1); d > 1e-7 {
		t.Errorf("SRGBEncode(1) = %v, want 1", SRGBEncode(1))
	}
	if d := math.Abs(float64(SRGBDecode(1)) - 1); d > 1e-7 {
		t.Errorf("SRGBDecode(1) = %v, want 1", SRGBDecode(1))
	}
}

// Both directions must be strictly increasing across the extended range, so no ordering
// of scene values is ever destroyed.
func TestSRGBMonotonic(t *testing.T) {
	prevE, prevD := float32(math.Inf(-1)), float32(math.Inf(-1))
	for i := -4000; i <= 8000; i++ {
		v := float32(i) / 1000
		e, d := SRGBEncode(v), SRGBDecode(v)
		if e <= prevE {
			t.Fatalf("SRGBEncode not increasing at v=%v: %v after %v", v, e, prevE)
		}
		if d <= prevD {
			t.Fatalf("SRGBDecode not increasing at v=%v: %v after %v", v, d, prevD)
		}
		prevE, prevD = e, d
	}
}

func BenchmarkSRGBDecode(b *testing.B) {
	var acc float32
	for i := range b.N {
		acc += SRGBDecode(float32(i%1000) / 1000)
	}
	_ = acc
}

// allTransfers is every transfer function the package ships, addressed as a pair so
// the generic properties below are asserted once rather than per curve.
func allTransfers() []Transfer {
	return []Transfer{transferSRGB, transferAdobeRGB, transferBT2020, transferLinear}
}

// TestEveryTransferRoundTrips is the headline requirement: each curve must be an
// exact mutual inverse of itself in both directions, across the extended range, not
// just over [0,1].
//
// Tolerance is relative to max(|v|, 1e-3) so it means the same thing at v=64 as at
// v=0.003. 1e-6 is a little over float32's 1.2e-7 epsilon, which is the floor for
// any two-step conversion through float32.
func TestEveryTransferRoundTrips(t *testing.T) {
	const relTol = 1e-6
	vals := []float32{-8, -4, -1.5, -0.5, -0.05, -0.003, -1e-6, 0, 1e-6, 0.003,
		0.018, 0.05, 0.5, 0.9, 1, 1.0001, 1.5, 2, 4, 8, 64}
	for _, tf := range allTransfers() {
		var worst float64
		for _, v := range vals {
			back := tf.Decode(tf.Encode(v))
			rel := math.Abs(float64(back-v)) / math.Max(math.Abs(float64(v)), 1e-3)
			if rel > relTol {
				t.Errorf("%s: Decode(Encode(%v)) = %v (rel err %g > %g)", tf.Name, v, back, rel, relTol)
			}
			worst = math.Max(worst, rel)

			fwd := tf.Encode(tf.Decode(v))
			rel = math.Abs(float64(fwd-v)) / math.Max(math.Abs(float64(v)), 1e-3)
			if rel > relTol {
				t.Errorf("%s: Encode(Decode(%v)) = %v (rel err %g > %g)", tf.Name, v, fwd, rel, relTol)
			}
			worst = math.Max(worst, rel)
		}
		t.Logf("%-18s worst relative round-trip error over [-8, 64]: %g", tf.Name, worst)
	}
}

// TestEveryTransferAnchorsAndMonotonicity: 0 -> 0 and 1 -> 1 are the two points every
// RGB encoding agrees on, and both directions must be strictly increasing so no
// ordering of scene values is ever destroyed (which would flatten gradients into
// bands, or invert them).
func TestEveryTransferAnchorsAndMonotonicity(t *testing.T) {
	for _, tf := range allTransfers() {
		if tf.Encode(0) != 0 || tf.Decode(0) != 0 {
			t.Errorf("%s: 0 must map to 0 both ways, got encode %v decode %v",
				tf.Name, tf.Encode(0), tf.Decode(0))
		}
		if d := math.Abs(float64(tf.Encode(1)) - 1); d > 1e-6 {
			t.Errorf("%s: Encode(1) = %v, want 1", tf.Name, tf.Encode(1))
		}
		if d := math.Abs(float64(tf.Decode(1)) - 1); d > 1e-6 {
			t.Errorf("%s: Decode(1) = %v, want 1", tf.Name, tf.Decode(1))
		}
		prevE, prevD := float32(math.Inf(-1)), float32(math.Inf(-1))
		for i := -2000; i <= 4000; i++ {
			v := float32(i) / 1000
			e, d := tf.Encode(v), tf.Decode(v)
			if e <= prevE {
				t.Fatalf("%s: Encode not increasing at v=%v: %v after %v", tf.Name, v, e, prevE)
			}
			if d <= prevD {
				t.Fatalf("%s: Decode not increasing at v=%v: %v after %v", tf.Name, v, d, prevD)
			}
			prevE, prevD = e, d
		}
	}
}

// TestNoTransferClamps: every curve must carry extended-range values through, so the
// caller — not the OETF — decides where to quantize. A clamp here silently deletes
// HDR headroom, which is the entire point of the pipeline.
func TestNoTransferClamps(t *testing.T) {
	for _, tf := range allTransfers() {
		if got := tf.Encode(4); got <= 1 {
			t.Errorf("%s: Encode(4) = %v, clamped; headroom lost", tf.Name, got)
		}
		if got := tf.Decode(4); got <= 1 {
			t.Errorf("%s: Decode(4) = %v, clamped", tf.Name, got)
		}
		if got := tf.Encode(-0.5); got >= 0 {
			t.Errorf("%s: Encode(-0.5) = %v; a negative linear value must stay negative", tf.Name, got)
		}
		if got := tf.Decode(-0.5); got >= 0 {
			t.Errorf("%s: Decode(-0.5) = %v; want < 0", tf.Name, got)
		}
	}
}

// TestAdobeRGBGammaIsTheExactRational guards the constant itself. 563/256 is what the
// Adobe RGB (1998) specification writes (as 2 51/256); shipping 2.2 instead is the
// standard mistake and costs ~0.5% at mid-grey.
func TestAdobeRGBGammaIsTheExactRational(t *testing.T) {
	if AdobeRGBGamma != 2.19921875 {
		t.Errorf("AdobeRGBGamma = %v, want 2.19921875 (= 563/256)", AdobeRGBGamma)
	}
	// Encoded 0.5 decodes to 2^-gamma exactly for a pure power law.
	want := math.Pow(0.5, AdobeRGBGamma)
	if got := float64(AdobeRGBDecode(0.5)); math.Abs(got-want) > 1e-7 {
		t.Errorf("AdobeRGBDecode(0.5) = %v, want %v", got, want)
	}
	// If it were 2.2, mid-grey would differ by this much; the test above must be
	// tight enough to tell them apart.
	if d := math.Abs(math.Pow(0.5, 2.2) - want); d < 1e-4 {
		t.Fatalf("2.2 and 563/256 differ by only %g at mid-grey; tolerance above is too loose", d)
	}
}

// TestAdobeRGBHasNoLinearToe: a pure power law has no linear segment, so near black
// it must fall far below sRGB's 1/12.92 slope. Getting this wrong is invisible in
// highlights and glaring in shadows.
func TestAdobeRGBHasNoLinearToe(t *testing.T) {
	for _, v := range []float32{1e-4, 1e-3, 5e-3, 0.02} {
		a, s := float64(AdobeRGBDecode(v)), float64(SRGBDecode(v))
		if a >= s {
			t.Errorf("AdobeRGBDecode(%v) = %v >= SRGBDecode(%v) = %v; the toe is missing from sRGB or present in Adobe RGB",
				v, a, v, s)
		}
	}
	// Multiplicativity is the defining property of a pure power law and is false
	// for any curve with a linear segment.
	for _, p := range [][2]float64{{0.5, 0.25}, {0.9, 0.1}, {0.3, 0.3}} {
		lhs := float64(AdobeRGBDecode(float32(p[0] * p[1])))
		rhs := float64(AdobeRGBDecode(float32(p[0]))) * float64(AdobeRGBDecode(float32(p[1])))
		if d := math.Abs(lhs - rhs); d > 1e-6 {
			t.Errorf("AdobeRGBDecode(%v*%v): %v vs %v, differ by %g", p[0], p[1], lhs, rhs, d)
		}
	}
}

// TestGammaHelpersInvertAndMatchAdobeRGB checks the generic power-law helpers,
// including the odd extension into negatives (where a bare math.Pow returns NaN) and
// the non-positive-gamma guard.
func TestGammaHelpersInvertAndMatchAdobeRGB(t *testing.T) {
	for _, g := range []float64{1, 1.8, 2.0, AdobeRGBGamma, 2.2, 2.4, 2.6} {
		for _, v := range []float32{-4, -0.5, -1e-4, 0, 1e-4, 0.5, 1, 3.7} {
			back := GammaDecode(GammaEncode(v, g), g)
			rel := math.Abs(float64(back-v)) / math.Max(math.Abs(float64(v)), 1e-3)
			if rel > 1e-6 {
				t.Errorf("gamma %v: Decode(Encode(%v)) = %v (rel err %g)", g, v, back, rel)
			}
			if e := GammaEncode(v, g); math.IsNaN(float64(e)) {
				t.Errorf("gamma %v: Encode(%v) is NaN; odd extension missing", g, v)
			}
			// Sign must be preserved, not folded.
			if v < 0 && GammaEncode(v, g) >= 0 {
				t.Errorf("gamma %v: Encode(%v) = %v, sign lost", g, v, GammaEncode(v, g))
			}
		}
	}
	for _, v := range []float32{-1, 0.25, 2} {
		if got := GammaEncode(v, AdobeRGBGamma); got != AdobeRGBEncode(v) {
			t.Errorf("GammaEncode(%v, AdobeRGBGamma) = %v, AdobeRGBEncode = %v", v, got, AdobeRGBEncode(v))
		}
		if got := GammaDecode(v, AdobeRGBGamma); got != AdobeRGBDecode(v) {
			t.Errorf("GammaDecode(%v, AdobeRGBGamma) = %v, AdobeRGBDecode = %v", v, got, AdobeRGBDecode(v))
		}
		// gamma <= 0 has no meaning; the guard must return the input rather than
		// an infinity that would poison a whole image.
		for _, g := range []float64{0, -1} {
			if GammaEncode(v, g) != v || GammaDecode(v, g) != v {
				t.Errorf("gamma %v must degrade to the identity, got %v / %v",
					g, GammaEncode(v, g), GammaDecode(v, g))
			}
		}
	}
}

// TestBT2020KneeIsSmooth: the whole reason this package carries the exact constants
// rather than BT.2020's tabulated (1.099, 0.018) is that only the exact pair makes
// the linear and power segments meet with both matching value and matching slope. A
// kink at the knee sits exactly where shadow detail lives.
func TestBT2020KneeIsSmooth(t *testing.T) {
	const beta = bt2020Beta
	const eps = 1e-7
	lo, hi := float64(BT2020Encode(beta-eps)), float64(BT2020Encode(beta+eps))
	if d := math.Abs(lo - hi); d > 1e-6 {
		t.Errorf("value discontinuity at the knee: %v vs %v (jump %g)", lo, hi, d)
	}
	// One-sided slopes, in float64 to keep the difference quotient meaningful.
	const h = 1e-6
	slopeLo := (float64(BT2020Encode(beta)) - float64(BT2020Encode(beta-h))) / h
	slopeHi := (float64(BT2020Encode(beta+h)) - float64(BT2020Encode(beta))) / h
	if d := math.Abs(slopeLo - slopeHi); d > 2e-2 {
		t.Errorf("slope discontinuity at the knee: %v vs %v (kink %g)", slopeLo, slopeHi, d)
	}
	if math.Abs(slopeLo-bt2020Slope) > 2e-2 {
		t.Errorf("below-knee slope %v, want %v", slopeLo, bt2020Slope)
	}
	// The rounded constants BT.2020 tabulates would fail the above; confirm they
	// really are different, so this test is not vacuous.
	rounded := 1.099*math.Pow(beta, 0.45) - 0.099
	exact := float64(BT2020Encode(beta))
	if math.Abs(rounded-exact) < 1e-6 {
		t.Fatalf("rounded and exact BT.2020 constants agree to %g at the knee; test is vacuous",
			math.Abs(rounded-exact))
	}
}

// TestBT2020DecodeKneeMatchesEncodeKnee: the decode branch must switch at the encoded
// image of the encode branch's threshold, or the two are inverses of different curves
// in the sliver between the two thresholds.
func TestBT2020DecodeKneeMatchesEncodeKnee(t *testing.T) {
	encodedKnee := float64(BT2020Encode(bt2020Beta))
	if d := math.Abs(encodedKnee - bt2020Slope*bt2020Beta); d > 1e-7 {
		t.Errorf("encode knee maps to %v but decode switches at %v (differ by %g)",
			encodedKnee, bt2020Slope*bt2020Beta, d)
	}
	for _, v := range []float32{0.0810, 0.08124, 0.0813, 0.0815} {
		back := BT2020Encode(BT2020Decode(v))
		if d := math.Abs(float64(back - v)); d > 1e-6 {
			t.Errorf("round trip across the decode knee at %v gave %v (err %g)", v, back, d)
		}
	}
}

// TestBT2020IsNotPQOrHLG documents scope: this is Rec. 2020's SDR curve. If someone
// later wires a PQ signal through it, these anchors are what will fail.
func TestBT2020IsNotPQOrHLG(t *testing.T) {
	// PQ's EOTF at code 0.5 is ~92 cd/m2 / 10000 = 0.0092 of peak; the SDR curve
	// gives ~0.26 of peak. They are not interchangeable.
	if got := float64(BT2020Decode(0.5)); got < 0.2 || got > 0.3 {
		t.Errorf("BT2020Decode(0.5) = %v; want ~0.259, the SDR curve, not PQ or HLG", got)
	}
}

// TestTransferPairsAreWiredToTheirFunctions guards against a copy-paste swap in the
// Transfer table, which would silently apply the wrong curve to a whole space.
func TestTransferPairsAreWiredToTheirFunctions(t *testing.T) {
	for _, c := range []struct {
		tf       Transfer
		enc, dec func(float32) float32
	}{
		{transferSRGB, SRGBEncode, SRGBDecode},
		{transferAdobeRGB, AdobeRGBEncode, AdobeRGBDecode},
		{transferBT2020, BT2020Encode, BT2020Decode},
		{transferLinear, LinearEncode, LinearDecode},
	} {
		for _, v := range []float32{-0.3, 0.02, 0.5, 2} {
			if got, want := c.tf.Encode(v), c.enc(v); got != want {
				t.Errorf("%s.Encode(%v) = %v, want %v", c.tf.Name, v, got, want)
			}
			if got, want := c.tf.Decode(v), c.dec(v); got != want {
				t.Errorf("%s.Decode(%v) = %v, want %v", c.tf.Name, v, got, want)
			}
		}
		if c.tf.Name == "" {
			t.Error("a Transfer has no name")
		}
	}
	// The four curves must actually be four different curves.
	for i, a := range allTransfers() {
		for j, b := range allTransfers() {
			if i >= j {
				continue
			}
			if a.Decode(0.25) == b.Decode(0.25) && a.Decode(0.75) == b.Decode(0.75) {
				t.Errorf("%s and %s are the same curve", a.Name, b.Name)
			}
		}
	}
}

// TestLinearTransferIsExactlyTheIdentity: the linear "curve" must not perturb a
// single bit, so a linear source can pass through the machinery for free.
func TestLinearTransferIsExactlyTheIdentity(t *testing.T) {
	for _, v := range []float32{-1e30, -1, -1e-30, 0, 1e-30, 0.5, 1, 1e30} {
		if LinearEncode(v) != v || LinearDecode(v) != v {
			t.Errorf("linear transfer perturbed %v", v)
		}
	}
}

func BenchmarkAdobeRGBDecode(b *testing.B) {
	var acc float32
	for i := range b.N {
		acc += AdobeRGBDecode(float32(i%1000) / 1000)
	}
	_ = acc
}

func BenchmarkBT2020Decode(b *testing.B) {
	var acc float32
	for i := range b.N {
		acc += BT2020Decode(float32(i%1000) / 1000)
	}
	_ = acc
}
