package main

import (
	"testing"

	"github.com/invis/arw2uhdr/internal/imaging"
)

// ramp encodes the pixel coordinate in the R and G channels and a panel id in B,
// so a layout helper that drops, duplicates or swaps a panel is detectable.
func ramp(w, h int, id float32) *imaging.Image {
	im := imaging.New(w, h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			im.Set(x, y, float32(x), float32(y), id)
		}
	}
	return im
}

// The whole point of this command is that the left panel is one mode and the right
// panel is the other. If sideBySide mixed them up or overlapped them, the picture
// would look plausible and be wrong.
func TestSideBySideKeepsThePanelsSeparateAndInOrder(t *testing.T) {
	const gap = 6
	a, b := ramp(5, 4, 1), ramp(5, 4, 2)
	got := sideBySide(a, b)
	if got.W != 5*2+gap || got.H != 4 {
		t.Fatalf("sideBySide gave %dx%d, want %dx%d", got.W, got.H, 5*2+gap, 4)
	}
	for y := 0; y < 4; y++ {
		for x := 0; x < 5; x++ {
			if r, g, id := got.At(x, y); r != float32(x) || g != float32(y) || id != 1 {
				t.Fatalf("left panel at (%d,%d) = (%v,%v,%v), want (%d,%d,1)", x, y, r, g, id, x, y)
			}
			if r, g, id := got.At(x+5+gap, y); r != float32(x) || g != float32(y) || id != 2 {
				t.Fatalf("right panel at (%d,%d) = (%v,%v,%v), want (%d,%d,2)", x, y, r, g, id, x, y)
			}
		}
		// The gutter between them must stay untouched.
		for x := 5; x < 5+gap; x++ {
			if r, g, id := got.At(x, y); r != 0 || g != 0 || id != 0 {
				t.Errorf("gutter pixel (%d,%d) = (%v,%v,%v), want black", x, y, r, g, id)
			}
		}
	}
}

func TestStackPutsTheSecondPanelBelowTheFirst(t *testing.T) {
	const gap = 6
	a, b := ramp(5, 3, 1), ramp(5, 4, 2)
	got := stack(a, b)
	if got.W != 5 || got.H != 3+4+gap {
		t.Fatalf("stack gave %dx%d, want %dx%d", got.W, got.H, 5, 3+4+gap)
	}
	if _, _, id := got.At(0, 0); id != 1 {
		t.Errorf("top row came from panel %v, want 1", id)
	}
	if _, _, id := got.At(0, 3+gap); id != 2 {
		t.Errorf("row %d came from panel %v, want 2", 3+gap, id)
	}
	for y := 3; y < 3+gap; y++ {
		if _, _, id := got.At(0, y); id != 0 {
			t.Errorf("gutter row %d is not black (id=%v)", y, id)
		}
	}
}

func TestStackHandlesDifferentWidths(t *testing.T) {
	got := stack(ramp(9, 2, 1), ramp(4, 2, 2))
	if got.W != 9 {
		t.Errorf("stack width %d, want the wider panel's 9", got.W)
	}
	// The narrower panel must not be stretched or wrapped past its own width.
	if _, _, id := got.At(8, 2+6); id != 0 {
		t.Errorf("narrow panel wrapped into x=8 (id=%v)", id)
	}
}

func TestTonemapIsMonotonicAndBounded(t *testing.T) {
	im := imaging.New(6, 1)
	vals := []float32{0, 0.25, 1, 4, 100, 1e6}
	for i, v := range vals {
		im.Set(i, 0, v, v, v)
	}
	got := tonemap(im)
	prev := float32(-1)
	for i, v := range vals {
		r, _, _ := got.At(i, 0)
		if r < 0 || r >= 1.0000001 {
			t.Errorf("tonemap(%v) = %v, outside [0,1)", v, r)
		}
		if r < prev {
			t.Errorf("tonemap is not monotonic: %v -> %v after %v", v, r, prev)
		}
		prev = r
	}
	if r, _, _ := got.At(0, 0); r != 0 {
		t.Errorf("tonemap(0) = %v, want 0", r)
	}
	if r, _, _ := got.At(2, 0); r < 0.49 || r > 0.51 {
		t.Errorf("tonemap(1) = %v, want 0.5 (Reinhard)", r)
	}
}

func TestOrientRotatesTheRightWay(t *testing.T) {
	im := ramp(4, 3, 1)
	o6 := orient(im, 6)
	if o6.W != im.H || o6.H != im.W {
		t.Fatalf("orient 6 gave %dx%d, want %dx%d", o6.W, o6.H, im.H, im.W)
	}
	if r, g, _ := o6.At(o6.W-1, 0); r != 0 || g != 0 {
		t.Errorf("orient 6 (90 CW): stored (0,0) should land top-right, found (%v,%v)", r, g)
	}
	o8 := orient(im, 8)
	if o8.W != im.H || o8.H != im.W {
		t.Fatalf("orient 8 gave %dx%d, want %dx%d", o8.W, o8.H, im.H, im.W)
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
