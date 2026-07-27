package sonylens

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/invis/arw2uhdr/internal/imaging"
)

func TestSplineInterpolatesKnots(t *testing.T) {
	xs := []float64{0, 0.25, 0.5, 0.75, 1.0}
	ys := []float64{1.0, 1.02, 0.99, 0.95, 0.90}
	s := newCubicSpline(xs, ys)
	for i := range xs {
		if got := s.eval(xs[i]); math.Abs(got-ys[i]) > 1e-9 {
			t.Errorf("spline at knot %v = %v, want %v", xs[i], got, ys[i])
		}
	}
	// clamps outside range
	if got := s.eval(-1); got != ys[0] {
		t.Errorf("left clamp = %v, want %v", got, ys[0])
	}
	if got := s.eval(2); got != ys[len(ys)-1] {
		t.Errorf("right clamp = %v, want %v", got, ys[len(ys)-1])
	}
}

// With all-zero distortion knots and no CA, the warp is the identity map.
func TestWarpIdentityOnZeroKnots(t *testing.T) {
	im := imaging.New(64, 48)
	for y := 0; y < im.H; y++ {
		for x := 0; x < im.W; x++ {
			im.Set(x, y, float32(x)/64, float32(y)/48, 0.5)
		}
	}
	cp := &CorrParams{HasDistortion: true, DistortionN: 11, Distortion: make([]int16, 11)}
	out := sonyWarpForTest(im, cp)
	var maxDiff float32
	for i := range im.Pix {
		d := float32(math.Abs(float64(out.Pix[i] - im.Pix[i])))
		if d > maxDiff {
			maxDiff = d
		}
	}
	if maxDiff > 1e-3 {
		t.Errorf("zero-knot warp not identity: maxDiff=%v", maxDiff)
	}
}

// A flat image with positive vignetting knots (increasing toward the corner)
// must be brightened more at the corners than at the center.
func TestVignettingBrightensCorners(t *testing.T) {
	W, H := 80, 60
	im := imaging.New(W, H)
	for i := range im.Pix {
		im.Pix[i] = 0.5
	}
	// zero at center, rising to the corner
	vign := make([]int16, 11)
	for i := range vign {
		vign[i] = int16(i * 400)
	}
	cp := &CorrParams{
		HasDistortion: true, DistortionN: 11, Distortion: make([]int16, 11),
		HasVignetting: true, VignettingN: len(vign), Vignetting: vign,
	}
	out := Warp(im, cp, WarpConfig{CropScale: 1, ApplyVignetting: true})
	center := out.Pix[(H/2*W+W/2)*3]
	corner := out.Pix[0]
	if !(corner > center+1e-3) {
		t.Errorf("corner (%v) not brighter than center (%v)", corner, center)
	}
	if math.Abs(float64(center)-0.5) > 5e-3 {
		t.Errorf("center gain should be ~1 (0.5), got %v", center)
	}
}

// Vignetting disabled must leave brightness untouched even when knots exist.
func TestVignettingDisabledIsPhotometricIdentity(t *testing.T) {
	im := imaging.New(40, 30)
	for i := range im.Pix {
		im.Pix[i] = 0.5
	}
	cp := &CorrParams{
		HasDistortion: true, DistortionN: 11, Distortion: make([]int16, 11),
		HasVignetting: true, VignettingN: 11, Vignetting: []int16{0, 100, 200, 400, 800, 1600, 2400, 3200, 4000, 5000, 6000},
	}
	out := Warp(im, cp, WarpConfig{CropScale: 1, ApplyVignetting: false})
	for i := range out.Pix {
		if math.Abs(float64(out.Pix[i])-0.5) > 1e-3 {
			t.Fatalf("disabled vignetting changed pixel %d: %v", i, out.Pix[i])
		}
	}
}

func sonyWarpForTest(im *imaging.Image, cp *CorrParams) *imaging.Image {
	return Warp(im, cp, WarpConfig{CropScale: 1.0, ApplyCA: false})
}

// degenerateWarpCases are correction profiles that advertise a correction via a Has*
// bit but carry no usable knots. factorSpline returns nil for an empty knot slice, so
// each of these used to reach a nil *cubicSpline inside the pixel loop.
var degenerateWarpCases = map[string]struct {
	cp  *CorrParams
	cfg WarpConfig
}{
	"ca-flag-no-knots": {
		cp:  &CorrParams{HasCA: true, CATotal: 22},
		cfg: WarpConfig{CropScale: 1, ApplyCA: true},
	},
	"ca-flag-empty-slices": {
		cp:  &CorrParams{HasCA: true, CARed: []int16{}, CABlue: []int16{}},
		cfg: WarpConfig{CropScale: 1, ApplyCA: true},
	},
	"ca-single-knot": {
		cp:  &CorrParams{HasCA: true, CATotal: 2, CARed: []int16{512}, CABlue: []int16{-512}},
		cfg: WarpConfig{CropScale: 1, ApplyCA: true},
	},
	"vignetting-flag-no-knots": {
		cp:  &CorrParams{HasVignetting: true, VignettingN: 16},
		cfg: WarpConfig{CropScale: 1, ApplyVignetting: true},
	},
	"distortion-flag-no-knots": {
		cp:  &CorrParams{HasDistortion: true, DistortionN: 11},
		cfg: WarpConfig{CropScale: 1},
	},
	"nil-params": {
		cp:  nil,
		cfg: WarpConfig{CropScale: 1, ApplyCA: true, ApplyVignetting: true},
	},
	"everything-empty": {
		cp:  &CorrParams{HasDistortion: true, HasCA: true, HasVignetting: true},
		cfg: WarpConfig{CropScale: 1, ApplyCA: true, ApplyVignetting: true},
	},
}

// TestWarpDegenerateProfiles runs each degenerate profile in a subprocess. The nil
// deref this guards against fires inside a goroutine spawned by imaging.ParallelBands,
// so recover() in this process cannot catch it — the test binary dies outright and
// takes every other test in the package with it. Re-executing the test binary per case
// turns that crash into a normal, attributable test failure.
func TestWarpDegenerateProfiles(t *testing.T) {
	if name := os.Getenv("SONYLENS_WARP_CASE"); name != "" {
		runDegenerateWarpCase(name)
		return
	}
	for name := range degenerateWarpCases {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestWarpDegenerateProfiles$", "-test.v")
			cmd.Env = append(os.Environ(), "SONYLENS_WARP_CASE="+name)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("Warp failed for profile %q: %v\n%s", name, err, headLines(out, 8))
			}
		})
	}
}

// runDegenerateWarpCase is the subprocess body: warp a small image with the named
// profile and check the result is well formed. It exits non-zero (or crashes) on
// failure, which the parent reports.
func runDegenerateWarpCase(name string) {
	c, ok := degenerateWarpCases[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown case %q\n", name)
		os.Exit(1)
	}
	const W, H = 48, 32
	src := imaging.New(W, H)
	for y := range H {
		for x := range W {
			src.Set(x, y, float32(x)/W, float32(y)/H, 0.5)
		}
	}
	out := Warp(src, c.cp, c.cfg)
	if out == nil || out.W != W || out.H != H {
		fmt.Fprintf(os.Stderr, "case %q: bad output dimensions\n", name)
		os.Exit(1)
	}
	for i, v := range out.Pix {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			fmt.Fprintf(os.Stderr, "case %q: non-finite pixel %d = %v\n", name, i, v)
			os.Exit(1)
		}
	}
	// With no usable knots the geometry must be untouched, so the warp is the identity.
	if name == "ca-flag-no-knots" || name == "ca-flag-empty-slices" || name == "everything-empty" ||
		name == "distortion-flag-no-knots" || name == "vignetting-flag-no-knots" || name == "nil-params" {
		var maxDiff float64
		for i := range src.Pix {
			if d := math.Abs(float64(out.Pix[i] - src.Pix[i])); d > maxDiff {
				maxDiff = d
			}
		}
		if maxDiff > 1e-3 {
			fmt.Fprintf(os.Stderr, "case %q: knot-less warp is not the identity, maxDiff=%v\n", name, maxDiff)
			os.Exit(1)
		}
	}
}

func headLines(b []byte, n int) string {
	lines := strings.Split(string(b), "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

// dtSonyVignette is a literal transcription of darktable's Sony vignetting factor
// (src/iop/lens.cc, _init_coeffs_md_v1, CORRECTION_TYPE_SONY, with cor_vig_ft at its
// default of 1), including the "use the square of the correction factor" step:
//
//	vig[i] = powf(2, 0.5f - powf(2, p->cor_vig_ft * vignetting[i] * powf(2, -13) - 1));
//	vig[i] *= vig[i];
//
// darktable then divides the pixel by it (buf[idx + c] /= MAX(1e-4, sf)), so the
// gain a multiply-based implementation needs is its reciprocal. Spelled out the long
// way on purpose: vignetteGain is the collapsed form, and the point of this test is
// that the collapse is faithful.
func dtSonyVignette(v int16) float64 {
	f := math.Pow(2, 0.5-math.Pow(2, float64(v)*math.Pow(2, -13)-1))
	return f * f
}

func TestVignetteGainMatchesDarktable(t *testing.T) {
	// The real 0x7032 knots of the seven RX100M7A samples, plus the extremes of the
	// int16 range the parser can hand over.
	knots := []int16{
		0, 27, 15, 51, 67, 174, 275, 597, 977, 1520, 2228, 3079, 4006, 4955, 5935, 6897,
		119, 138, 142, 166, 178, 220, 310, 462, 744, 1111, 1728, 2989, 4244,
		201, 567, 1083, 1989, 3473, 5538, 6994,
		83, 111, 115, 134, 170, 259, 849, 1424, 2294, 3933, 5320,
		31, 127, 193, 252, 340, 439, 575, 726, 1303, 2169, 3271, 4688, 6133,
		7, 11, 39, 71, 95, 275, 417, 619, 1327, 2344, 3625, 5103, 6639,
		1, -1, 32767, -32768,
	}
	var worst float64
	for _, v := range knots {
		want := 1 / dtSonyVignette(v)
		got := vignetteGain(v)
		d := math.Abs(got - want)
		if rel := d / want; rel > 1e-12 {
			t.Errorf("vignetteGain(%d) = %.12g, darktable reciprocal = %.12g (rel %g)", v, got, want, rel)
		}
		worst = math.Max(worst, d)
	}
	t.Logf("worst absolute difference over %d knots: %g", len(knots), worst)
}

// The three things about the gain that are easy to get backwards, pinned separately
// from the reference so a wrong sign cannot hide behind a matching reference.
func TestVignetteGainDirectionAndMagnitude(t *testing.T) {
	if got := vignetteGain(0); got != 1 {
		t.Errorf("vignetteGain(0) = %v, want exactly 1: a zero knot means no correction", got)
	}
	// Monotonically increasing: larger knot, darker corner, more gain.
	prev := vignetteGain(0)
	for v := int16(1); v < 8000; v += 37 {
		g := vignetteGain(v)
		if g <= prev {
			t.Fatalf("vignetteGain(%d) = %v is not above vignetteGain(%d) = %v", v, g, v-37, prev)
		}
		prev = g
	}
	// Magnitude at the largest knot the samples carry. 6994 is DSC01063/DSC01617 at
	// 9mm; darktable's transmission there is 0.5715, so the gain is 1.750 = +0.807
	// stops. The old 1 + v*2^-14 reading gave 1.427 = +0.513 stops.
	got := vignetteGain(6994)
	if math.Abs(got-1.749818) > 1e-5 {
		t.Errorf("vignetteGain(6994) = %.6f, want 1.749818 (+0.807 stops)", got)
	}
	if old := 1 + 6994.0/16384.0; math.Abs(math.Log2(got)-math.Log2(old)) < 0.25 {
		t.Errorf("the new gain (%.4f) is not meaningfully different from the old one (%.4f)", got, old)
	}
}

// The gain has to survive the spline: a profile whose knots all sit at the corner
// value must come out as a uniform gain, and the corner of a real profile must land
// on the knot value rather than on whatever the spline extrapolates.
func TestVignetteSplineHitsTheKnots(t *testing.T) {
	knots := []int16{0, 0, 0, 0, 0, 0, 0, 0, 201, 567, 1083, 1989, 3473, 5538, 6994, 6994}
	sp := knotSpline(knots, vignetteGain)
	if sp == nil {
		t.Fatal("knotSpline returned nil for 16 knots")
	}
	for i, v := range knots {
		r := float64(i) / float64(len(knots)-1)
		if got, want := sp.eval(r), vignetteGain(v); math.Abs(got-want) > 1e-9 {
			t.Errorf("spline at r=%.4f (knot %d) = %.9f, want %.9f", r, i, got, want)
		}
	}
	if got := sp.eval(1); math.Abs(got-1.749818) > 1e-5 {
		t.Errorf("corner gain = %.6f, want the last knot's 1.749818", got)
	}
	if got := sp.eval(0); got != 1 {
		t.Errorf("centre gain = %v, want exactly 1", got)
	}
}
