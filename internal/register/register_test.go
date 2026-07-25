package register

import (
	"math"
	"testing"

	"github.com/invis/arw2uhdr/internal/imaging"
)

// synthetic textured image
func checker(W, H int) *imaging.Image {
	im := imaging.New(W, H)
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			v := float32(0.2)
			if (x/17+y/17)%2 == 0 {
				v = 0.8
			}
			// add fine detail so gradients are rich
			if (x/3+y/5)%2 == 0 {
				v += 0.1
			}
			im.Set(x, y, v, v, v)
		}
	}
	return im
}

// A grid with exactly one row or one column used to divide by GridY-1 == 0 and panic.
// Both axes are covered, plus the 1x1 corner case.
func TestEstimateSingleRowOrColumnGridDoesNotPanic(t *testing.T) {
	W, H := 600, 400
	ref := checker(W, H)
	mov := checker(W, H)
	cases := []struct{ gx, gy int }{
		{1, 13}, // single column
		{20, 1}, // single row
		{1, 1},  // single patch
		{2, 2},  // smallest grid that still divides
	}
	for _, c := range cases {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("Estimate panicked for GridX=%d GridY=%d: %v", c.gx, c.gy, r)
				}
			}()
			a := Estimate(ref, mov, Options{GridX: c.gx, GridY: c.gy})
			if math.IsNaN(a.Sx) || math.IsNaN(a.Sy) || math.IsNaN(a.OxFrac) || math.IsNaN(a.OyFrac) {
				t.Errorf("GridX=%d GridY=%d produced NaN affine %+v", c.gx, c.gy, a)
			}
		}()
	}
}

// gridPos must place a lone sample in the middle of the span and still span the full
// range end to end for n > 1.
func TestGridPos(t *testing.T) {
	if got := gridPos(10, 100, 0, 1); got != 60 {
		t.Errorf("gridPos(10,100,0,1)=%d, want 60 (centre of span)", got)
	}
	if got := gridPos(10, 100, 0, 5); got != 10 {
		t.Errorf("gridPos(10,100,0,5)=%d, want 10 (span start)", got)
	}
	if got := gridPos(10, 100, 4, 5); got != 110 {
		t.Errorf("gridPos(10,100,4,5)=%d, want 110 (span end)", got)
	}
}

// Negative option values are nonsensical; def must fall back to the defaults rather
// than leave them to produce an empty sample set or a bad allocation.
func TestDefClampsNonPositiveOptions(t *testing.T) {
	got := def(Options{WorkWidth: -1, Patch: -1, SearchRad: -1, GridX: -1, GridY: -1})
	want := def(Options{})
	if got != want {
		t.Errorf("def with negative fields = %+v, want defaults %+v", got, want)
	}
	// A value of exactly 1 is a real request and must survive.
	if o := def(Options{GridX: 1, GridY: 1}); o.GridX != 1 || o.GridY != 1 {
		t.Errorf("def coerced GridX/GridY of 1 to %d/%d", o.GridX, o.GridY)
	}
}

// A zero-sized reference used to divide by ref.W in the working-height computation.
func TestEstimateDegenerateImagesReturnIdentity(t *testing.T) {
	empty := imaging.New(0, 0)
	cases := []struct {
		name     string
		ref, mov *imaging.Image
	}{
		{"both empty", empty, empty},
		{"empty ref", empty, checker(64, 64)},
		{"empty mov", checker(64, 64), empty},
		{"nil ref", nil, checker(64, 64)},
	}
	for _, c := range cases {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: Estimate panicked: %v", c.name, r)
				}
			}()
			if a := Estimate(c.ref, c.mov, Options{}); a != Identity() {
				t.Errorf("%s: got %+v, want identity", c.name, a)
			}
		}()
	}
}

func TestEstimateRecoversScaleShift(t *testing.T) {
	W, H := 1200, 800
	ref := checker(W, H)
	// moving = ref sampled with a known affine: mov(x,y) = ref(1.006*x - 3, 1.008*y + 2)
	trueSx, trueSy := 1.006, 1.008
	trueOx, trueOy := -3.0, 2.0
	mov := imaging.New(W, H)
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			r, g, b := ref.SampleBilinear(trueSx*float64(x)+trueOx, trueSy*float64(y)+trueOy)
			mov.Set(x, y, r, g, b)
		}
	}
	// Estimate should recover an affine that maps ref-coords to the same mov sample.
	a := Estimate(ref, mov, Options{})
	// Apply(mov) should reproduce ref closely.
	rec := a.Apply(mov, W, H)
	var se, n float64
	for y := 100; y < H-100; y += 7 {
		for x := 100; x < W-100; x += 7 {
			i := (y*W + x) * 3
			d := float64(rec.Pix[i] - ref.Pix[i])
			se += d * d
			n++
		}
	}
	rmse := math.Sqrt(se / n)
	if rmse > 0.06 {
		t.Errorf("registration RMSE=%.4f too high (Sx=%.4f Sy=%.4f Ox=%.4f Oy=%.4f)",
			rmse, a.Sx, a.Sy, a.OxFrac*float64(W), a.OyFrac*float64(H))
	}
}
