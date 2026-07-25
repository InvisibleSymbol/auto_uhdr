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
