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
