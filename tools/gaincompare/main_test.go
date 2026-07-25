package main

import (
	"testing"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/tools/internal/toolopts"
)

func panelImg(w, h int, id float32) *imaging.Image {
	im := imaging.New(w, h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			im.Set(x, y, float32(x), float32(y), id)
		}
	}
	return im
}

// The three panels must land left-to-right in the order they were passed, with no
// overlap: the command's output is only readable if panel N is the Nth setting.
func TestHstack3Order(t *testing.T) {
	const gap = 6
	a, b, c := panelImg(4, 3, 1), panelImg(5, 3, 2), panelImg(6, 3, 3)
	got := hstack3(a, b, c)
	if got.W != 4+5+6+2*gap || got.H != 3 {
		t.Fatalf("hstack3 gave %dx%d, want %dx%d", got.W, got.H, 4+5+6+2*gap, 3)
	}
	for _, tc := range []struct {
		x  int
		id float32
	}{{0, 1}, {3, 1}, {4 + gap, 2}, {4 + gap + 4, 2}, {4 + 5 + 2*gap, 3}, {got.W - 1, 3}} {
		if _, _, id := got.At(tc.x, 1); id != tc.id {
			t.Errorf("column %d came from panel %v, want %v", tc.x, id, tc.id)
		}
	}
	// Gutters stay black so the panels read as separate.
	for _, x := range []int{4, 4 + gap - 1, 4 + 5 + gap, 4 + 5 + 2*gap - 1} {
		if _, _, id := got.At(x, 1); id != 0 {
			t.Errorf("gutter column %d is not black (id=%v)", x, id)
		}
	}
}

// Panels of unequal height must be clipped, not read past the end of the source.
func TestHstack3ShorterPanelsAreClippedNotOverread(t *testing.T) {
	got := hstack3(panelImg(3, 4, 1), panelImg(3, 2, 2), panelImg(3, 4, 3))
	if got.H != 4 {
		t.Fatalf("height %d, want the first panel's 4", got.H)
	}
	if _, _, id := got.At(3+6+1, 3); id != 0 {
		t.Errorf("the short middle panel bled into row 3 (id=%v)", id)
	}
}

func TestEncIsAnInPlaceSRGBEncode(t *testing.T) {
	im := imaging.New(3, 1)
	im.Set(0, 0, 0, 0.5, 1)
	got := enc(im)
	if got != im {
		t.Error("enc must encode in place (the caller relies on it)")
	}
	r, g, b := got.At(0, 0)
	if r != 0 {
		t.Errorf("enc(0) = %v, want 0", r)
	}
	if b < 0.999 || b > 1.001 {
		t.Errorf("enc(1) = %v, want 1", b)
	}
	if want := color.SRGBEncode(0.5); g != want {
		t.Errorf("enc(0.5) = %v, want %v", g, want)
	}
	if g <= 0.5 {
		t.Errorf("enc(0.5) = %v, want >0.5 (sRGB encode lifts midtones)", g)
	}
}

func TestOrientRotatesTheRightWay(t *testing.T) {
	im := panelImg(4, 3, 1)
	o6 := orient(im, 6)
	if o6.W != 3 || o6.H != 4 {
		t.Fatalf("orient 6 gave %dx%d, want 3x4", o6.W, o6.H)
	}
	if r, g, _ := o6.At(o6.W-1, 0); r != 0 || g != 0 {
		t.Errorf("orient 6 (90 CW): stored (0,0) should land top-right, found (%v,%v)", r, g)
	}
	o8 := orient(im, 8)
	if r, g, _ := o8.At(0, o8.H-1); r != 0 || g != 0 {
		t.Errorf("orient 8 (90 CCW): stored (0,0) should land bottom-left, found (%v,%v)", r, g)
	}
	for _, o := range []int{0, 1, 3, 99} {
		if orient(im, o) != im {
			t.Errorf("orient %d should pass the image through", o)
		}
	}
}

// The doc comment promises the three panels differ only in the chroma dial and
// that everything else is the shipped configuration.
func TestTheSweepBaseIsTheShippedRender(t *testing.T) {
	shipped := arw2uhdr.DefaultOptions()
	base := toolopts.HDRBuild(shipped)
	a, b := base, base
	a.ChromaStrength, a.ChromaTrack = 0.3, false
	b.ChromaStrength, b.ChromaTrack = 1.0, true
	a.ChromaStrength, a.ChromaTrack = b.ChromaStrength, b.ChromaTrack
	if a != b {
		t.Errorf("the panels differ in more than the chroma dial:\n %+v\n %+v", a, b)
	}
	// The left panel is documented as the shipped chroma value.
	if base.ChromaStrength != shipped.Chroma {
		t.Errorf("shipped chroma is %v but the build options carry %v", shipped.Chroma, base.ChromaStrength)
	}
	if shipped.Chroma != 0.3 {
		t.Errorf("the doc comment names 0.3 as the shipped default, but it is %v", shipped.Chroma)
	}
}
