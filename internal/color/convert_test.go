package color

import (
	"errors"
	"math"
	"sort"
	"testing"
)

// TestDecodeToWorkingRoundTrips: the documented conversion path must be reversible
// for every space, over the extended range, in float32.
//
// Two tolerances, both there for a stated numerical reason rather than to make the
// test pass:
//
//   - relTol 1e-5, measured against the magnitude of the whole triple rather than of
//     the individual channel. The matrix step mixes channels, so recovering a 0.01
//     blue that travelled through the working space alongside a 4.0 red means
//     subtracting two large numbers; float32 does not carry enough digits to return
//     the small one to its own relative precision.
//   - absTol 1e-3 in encoded units, a quarter of an 8-bit code value (1/255 =
//     3.9e-3). This is what covers Adobe RGB near zero: its OETF is a pure power law
//     whose slope is infinite at the origin, so a 1e-6 residue left in a linear
//     value by cancellation in the matrix comes back as a ~7e-4 encoded value. The
//     worst case measured is 7.5e-4, i.e. 0.19 of an 8-bit code, and it occurs only
//     for a zero channel sitting next to a 4.0 one (21.6 in linear light). That is
//     the curve being ill-conditioned at 0, not the transform being wrong, and it is
//     far below anything a quantised output can represent.
func TestDecodeToWorkingRoundTrips(t *testing.T) {
	const (
		relTol = 1e-5
		absTol = 1e-3
	)
	vals := []float32{-0.5, -0.01, 0, 0.001, 0.05, 0.25, 0.5, 0.9, 1, 1.5, 4}
	for _, s := range Spaces() {
		var worstAbs, worstRel float64
		for _, r := range vals {
			for _, g := range vals {
				for _, b := range vals {
					scale := math.Max(math.Max(math.Abs(float64(r)), math.Abs(float64(g))),
						math.Max(math.Abs(float64(b)), 1e-2))
					lr, lg, lb := s.DecodeToWorking(r, g, b)
					br, bg, bb := s.EncodeFromWorking(lr, lg, lb)
					for i, pair := range [3][2]float32{{br, r}, {bg, g}, {bb, b}} {
						abs := math.Abs(float64(pair[0] - pair[1]))
						if abs > absTol && abs/scale > relTol {
							t.Errorf("%s: channel %d of (%v,%v,%v) round-tripped to %v (abs %g, rel %g)",
								s, i, r, g, b, pair[0], abs, abs/scale)
						}
						worstAbs = math.Max(worstAbs, abs)
						worstRel = math.Max(worstRel, abs/scale)
					}
				}
			}
		}
		t.Logf("%-12s worst round-trip error over [-0.5, 4]: %.3g absolute (%.3f of an 8-bit code), %.3g relative",
			s, worstAbs, worstAbs*255, worstRel)
	}
}

// TestDecodeToWorkingOrdersTheTwoSteps is the correctness claim that matters: the
// transfer function must be undone BEFORE the channels are mixed. Doing it the other
// way round is a plausible-looking implementation that silently tints everything, so
// it is checked against an explicit reference computation rather than a golden value.
func TestDecodeToWorkingOrdersTheTwoSteps(t *testing.T) {
	const r, g, b float32 = 0.8, 0.4, 0.2
	for _, s := range []Space{DisplayP3, AdobeRGB, BT2020} {
		gotR, gotG, gotB := s.DecodeToWorking(r, g, b)

		// Reference: decode, then matrix.
		m := s.ToWorking()
		wr, wg, wb := m.Apply(
			float64(s.Decode(r)), float64(s.Decode(g)), float64(s.Decode(b)))
		if math.Abs(float64(gotR)-wr) > 1e-6 || math.Abs(float64(gotG)-wg) > 1e-6 || math.Abs(float64(gotB)-wb) > 1e-6 {
			t.Errorf("%s: got (%v,%v,%v), want decode-then-matrix (%v,%v,%v)", s, gotR, gotG, gotB, wr, wg, wb)
		}

		// The wrong order (matrix, then decode) must produce a materially
		// different answer, otherwise this test proves nothing.
		xr, xg, xb := m.Apply(float64(r), float64(g), float64(b))
		br := float64(s.Decode(float32(xr)))
		if math.Abs(br-wr) < 1e-3 {
			t.Errorf("%s: matrix-then-decode differs from decode-then-matrix by only %g; "+
				"the test cannot distinguish the two orders", s, math.Abs(br-wr))
		}
		t.Logf("%-11s decode-then-matrix R=%.6f, matrix-then-decode R=%.6f (error %.4f)",
			s, wr, br, math.Abs(br-wr))
		_, _ = xg, xb
	}
}

// TestSRGBSourceIsBitExactlyUnchangedByTheMatrix: the common case must not pay for
// the general one. An sRGB source's linearisation has to equal a bare SRGBDecode,
// exactly, or wiring colour management in would perturb every existing output.
func TestSRGBSourceIsBitExactlyUnchangedByTheMatrix(t *testing.T) {
	for i := range 1001 {
		v := float32(i)/500 - 0.5 // -0.5 .. 1.5
		r, g, b := SRGB.DecodeToWorking(v, v*0.5, v*0.25)
		if r != SRGBDecode(v) || g != SRGBDecode(v*0.5) || b != SRGBDecode(v*0.25) {
			t.Fatalf("sRGB DecodeToWorking(%v) = (%v,%v,%v), want the bare EOTF (%v,%v,%v)",
				v, r, g, b, SRGBDecode(v), SRGBDecode(v*0.5), SRGBDecode(v*0.25))
		}
	}
}

func TestLinearizeRGBMatchesPerPixel(t *testing.T) {
	src := []float32{0.1, 0.2, 0.3, 0.9, 0.5, 0.05, 1.4, -0.2, 0.7}
	for _, s := range Spaces() {
		dst := make([]float32, len(src))
		if err := LinearizeRGB(dst, src, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		for i := 0; i < len(src); i += 3 {
			r, g, b := s.DecodeToWorking(src[i], src[i+1], src[i+2])
			if dst[i] != r || dst[i+1] != g || dst[i+2] != b {
				t.Errorf("%s pixel %d: buffer path gave (%v,%v,%v), per-pixel path gave (%v,%v,%v)",
					s, i/3, dst[i], dst[i+1], dst[i+2], r, g, b)
			}
		}
	}
}

func TestLinearizeRGBInPlace(t *testing.T) {
	src := []float32{0.1, 0.2, 0.3, 0.9, 0.5, 0.05}
	want := make([]float32, len(src))
	if err := LinearizeRGB(want, src, DisplayP3); err != nil {
		t.Fatal(err)
	}
	inplace := append([]float32(nil), src...)
	if err := LinearizeRGB(inplace, inplace, DisplayP3); err != nil {
		t.Fatal(err)
	}
	for i := range want {
		if want[i] != inplace[i] {
			t.Errorf("in-place value %d = %v, want %v", i, inplace[i], want[i])
		}
	}
}

func TestLinearizeRGBAndEncodeRGBRoundTrip(t *testing.T) {
	src := make([]float32, 3*64)
	for i := range src {
		src[i] = float32(i)/64 - 0.3
	}
	for _, s := range Spaces() {
		lin := make([]float32, len(src))
		back := make([]float32, len(src))
		if err := LinearizeRGB(lin, src, s); err != nil {
			t.Fatal(err)
		}
		if err := EncodeRGB(back, lin, s); err != nil {
			t.Fatal(err)
		}
		for i := range src {
			rel := math.Abs(float64(back[i]-src[i])) / math.Max(math.Abs(float64(src[i])), 1e-2)
			if rel > 1e-5 {
				t.Errorf("%s value %d: %v -> %v (rel %g)", s, i, src[i], back[i], rel)
			}
		}
	}
}

// TestLinearizeRGBRejectsUnknown is the whole point of the package in one assertion:
// converting from a space nobody established must fail loudly instead of quietly
// behaving like sRGB.
func TestLinearizeRGBRejectsUnknown(t *testing.T) {
	src := []float32{0.5, 0.5, 0.5}
	dst := make([]float32, 3)
	err := LinearizeRGB(dst, src, Unknown)
	if err == nil {
		t.Fatal("LinearizeRGB from Unknown returned no error")
	}
	if !errors.Is(err, ErrUnknownSpace) {
		t.Errorf("error %v does not wrap ErrUnknownSpace", err)
	}
	if dst[0] != 0 || dst[1] != 0 || dst[2] != 0 {
		t.Errorf("LinearizeRGB wrote %v before failing; it must not partially convert", dst)
	}
	if err := EncodeRGB(dst, src, Unknown); !errors.Is(err, ErrUnknownSpace) {
		t.Errorf("EncodeRGB from Unknown: %v, want ErrUnknownSpace", err)
	}
}

func TestLinearizeRGBRejectsMalformedBuffers(t *testing.T) {
	for _, c := range []struct {
		name     string
		dst, src []float32
	}{
		{"length mismatch", make([]float32, 3), make([]float32, 6)},
		{"not a multiple of 3", make([]float32, 4), make([]float32, 4)},
	} {
		if err := LinearizeRGB(c.dst, c.src, SRGB); !errors.Is(err, ErrBadBuffer) {
			t.Errorf("%s: LinearizeRGB error = %v, want ErrBadBuffer", c.name, err)
		}
		if err := EncodeRGB(c.dst, c.src, SRGB); !errors.Is(err, ErrBadBuffer) {
			t.Errorf("%s: EncodeRGB error = %v, want ErrBadBuffer", c.name, err)
		}
	}
	// Empty buffers are a legal no-op, not an error.
	if err := LinearizeRGB(nil, nil, SRGB); err != nil {
		t.Errorf("LinearizeRGB on empty buffers: %v", err)
	}
}

// TestUnmanagedDecodeErrorAgainstManaged quantifies the finding this work exists to
// fix: what happens when Display P3 or Adobe RGB pixels go through an unconditional
// sRGB decode with no matrix. The numbers are reported in stops, and the per-channel
// spread ("hue imbalance") is reported separately because that is the part a viewer
// reads as a colour cast rather than as brightness.
//
// These numbers are NOT the review's: the review weighted by the pixels of real
// photographs, this sweeps the encoded cube uniformly and so gives near-black
// triples the same weight as highlights, which inflates the tail. What the two
// agree on, and what this test asserts, is that the error is large and that it is
// per-channel.
func TestUnmanagedDecodeErrorAgainstManaged(t *testing.T) {
	const n = 32 // 32^3 = 32768 encoded triples spanning the cube
	for _, s := range []Space{DisplayP3, AdobeRGB} {
		var sum, count, worst, worstHue float64
		stops := make([]float64, 0, n*n*n*3)
		hues := make([]float64, 0, n*n*n)
		for ri := range n {
			for gi := range n {
				for bi := range n {
					r := float32(ri) / (n - 1)
					g := float32(gi) / (n - 1)
					b := float32(bi) / (n - 1)
					// managed: decode with the source EOTF, then matrix to working
					mr, mg, mb := s.DecodeToWorking(r, g, b)
					// unmanaged: what the pipeline does today
					ur, ug, ub := SRGBDecode(r), SRGBDecode(g), SRGBDecode(b)
					var per [3]float64
					for i, pair := range [3][2]float32{{mr, ur}, {mg, ug}, {mb, ub}} {
						m, u := float64(pair[0]), float64(pair[1])
						if m <= 1e-4 || u <= 1e-4 {
							per[i] = math.NaN()
							continue
						}
						d := math.Abs(math.Log2(u / m))
						per[i] = d
						sum += d
						count++
						worst = math.Max(worst, d)
						stops = append(stops, d)
					}
					lo, hi := math.Inf(1), math.Inf(-1)
					ok := true
					for _, v := range per {
						if math.IsNaN(v) {
							ok = false
							break
						}
						lo, hi = math.Min(lo, v), math.Max(hi, v)
					}
					if ok {
						hues = append(hues, hi-lo)
						worstHue = math.Max(worstHue, hi-lo)
					}
				}
			}
		}
		if count == 0 {
			t.Fatalf("%s: no samples", s)
		}
		mean := sum / count
		if mean < 0.01 {
			t.Errorf("%s: unmanaged decode differs from managed by only %.4f stops on average; "+
				"either the matrix is not being applied or the test is not measuring it", s, mean)
		}
		if worstHue < 0.05 {
			t.Errorf("%s: per-channel spread is only %.4f stops; the error is not the "+
				"per-channel divergence the review measured", s, worstHue)
		}
		t.Logf("%-11s unmanaged sRGB decode vs managed, uniform %d^3 sweep of the encoded cube: "+
			"mean %.3f st, p99 %.3f st, max %.3f st, p99 hue imbalance %.3f st",
			s, n, mean, percentile(stops, 0.99), worst, percentile(hues, 0.99))
	}
}

// percentile returns the p-quantile of xs (0 <= p <= 1). xs is sorted in place.
func percentile(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	sort.Float64s(xs)
	return xs[int(p*float64(len(xs)-1))]
}

func BenchmarkLinearizeRGBSRGB(b *testing.B) {
	src := make([]float32, 3*1024)
	dst := make([]float32, len(src))
	for i := range src {
		src[i] = float32(i%256) / 255
	}
	b.ResetTimer()
	for range b.N {
		_ = LinearizeRGB(dst, src, SRGB)
	}
}

func BenchmarkLinearizeRGBDisplayP3(b *testing.B) {
	src := make([]float32, 3*1024)
	dst := make([]float32, len(src))
	for i := range src {
		src[i] = float32(i%256) / 255
	}
	b.ResetTimer()
	for range b.N {
		_ = LinearizeRGB(dst, src, DisplayP3)
	}
}
