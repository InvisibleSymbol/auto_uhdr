package main

import (
	"math"
	"testing"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/imaging"
)

// pct prints the headline numbers of this command; a zero denominator happens on
// any frame with no clipped pixels at all.
func TestPct(t *testing.T) {
	cases := []struct {
		a, b int
		want float64
	}{
		{0, 0, 0}, // no clipped pixels: 0%, not NaN
		{5, 0, 0},
		{0, 10, 0},
		{1, 4, 25},
		{3, 3, 100},
		{1, 3, 100.0 / 3.0},
	}
	for _, tc := range cases {
		got := pct(tc.a, tc.b)
		if math.IsNaN(got) || math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("pct(%d, %d) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// The left half is linear SDR and the right half is a display-space gain map that
// must be decoded first, because the caller sRGB-encodes the whole panel afterwards.
// Getting that wrong makes the map look washed out but still plausible.
func TestSideBySideDecodesOnlyTheGainMapHalf(t *testing.T) {
	const gap = 8
	lin := imaging.New(3, 2)
	gm := imaging.New(3, 2)
	for y := 0; y < 2; y++ {
		for x := 0; x < 3; x++ {
			lin.Set(x, y, 0.25, 0.5, 0.75)
			gm.Set(x, y, 0.25, 0.5, 0.75)
		}
	}
	got := sideBySide(lin, gm)
	if got.W != 3*2+gap || got.H != 2 {
		t.Fatalf("sideBySide gave %dx%d, want %dx%d", got.W, got.H, 3*2+gap, 2)
	}
	// Left: copied through untouched.
	if r, g, b := got.At(1, 1); r != 0.25 || g != 0.5 || b != 0.75 {
		t.Errorf("left half = (%v,%v,%v), want the linear SDR (0.25,0.5,0.75) unchanged", r, g, b)
	}
	// Right: sRGB-decoded, so the round trip through the caller's encode is identity.
	wantR, wantG, wantB := color.SRGBDecode(0.25), color.SRGBDecode(0.5), color.SRGBDecode(0.75)
	r, g, b := got.At(1+3+gap, 1)
	if r != wantR || g != wantG || b != wantB {
		t.Errorf("right half = (%v,%v,%v), want the decoded (%v,%v,%v)", r, g, b, wantR, wantG, wantB)
	}
	if color.SRGBEncode(r) < 0.24 || color.SRGBEncode(r) > 0.26 {
		t.Errorf("the gain map does not survive the caller's sRGB encode: %v", color.SRGBEncode(r))
	}
	// The gutter stays black.
	for x := 3; x < 3+gap; x++ {
		if r, _, _ := got.At(x, 0); r != 0 {
			t.Errorf("gutter pixel %d is not black (%v)", x, r)
		}
	}
}

func TestOrientRotatesTheRightWay(t *testing.T) {
	im := imaging.New(4, 3)
	for y := 0; y < 3; y++ {
		for x := 0; x < 4; x++ {
			im.Set(x, y, float32(x), float32(y), 1)
		}
	}
	o6 := orient(im, 6)
	if o6.W != 3 || o6.H != 4 {
		t.Fatalf("orient 6 gave %dx%d, want 3x4", o6.W, o6.H)
	}
	if r, g, _ := o6.At(o6.W-1, 0); r != 0 || g != 0 {
		t.Errorf("orient 6 (90 CW): stored (0,0) should land top-right, found (%v,%v)", r, g)
	}
	o8 := orient(im, 8)
	if o8.W != 3 || o8.H != 4 {
		t.Fatalf("orient 8 gave %dx%d, want 3x4", o8.W, o8.H)
	}
	if r, g, _ := o8.At(0, o8.H-1); r != 0 || g != 0 {
		t.Errorf("orient 8 (90 CCW): stored (0,0) should land bottom-left, found (%v,%v)", r, g)
	}
	for _, o := range []int{0, 1, 3, 99} {
		if orient(im, o) != im {
			t.Errorf("orient %d should pass the image through", o)
		}
	}
}
