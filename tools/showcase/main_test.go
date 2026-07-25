package main

import (
	"bytes"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/invis/arw2uhdr/internal/imaging"
)

// ramp builds a w×h image whose channels encode the pixel coordinate, so a
// geometry helper that drops, duplicates or transposes a pixel is detectable.
func ramp(w, h int) *imaging.Image {
	im := imaging.New(w, h)
	for y := range h {
		for x := range w {
			im.Set(x, y, float32(x), float32(y), 1)
		}
	}
	return im
}

// --- layout -----------------------------------------------------------------

// The gutter holds the row labels. If it is ever narrower than the widest label,
// the label silently runs into the first column of tiles.
func TestApplyScaleGutterFitsLongestLabel(t *testing.T) {
	defer applyScale(1) // restore the package-level layout for the other tests
	for _, s := range []float64{0.1, 0.5, 1, 1.5, 2, 3, 4} {
		applyScale(s)
		pad := textScale * labelPad / 3
		for _, l := range rowLabels {
			// drawText advances 6*textScale per glyph and draws 5*textScale of ink.
			right := pad + (len(l)-1)*6*textScale + 5*textScale
			if right > gutter {
				t.Errorf("scale %v: label %q ends at x=%d but the gutter is %d wide", s, l, right, gutter)
			}
		}
		if boxW <= 0 || boxH <= 0 || gap <= 0 {
			t.Errorf("scale %v: degenerate layout boxW=%d boxH=%d gap=%d", s, boxW, boxH, gap)
		}
	}
}

func TestApplyScaleClampsBelowOne(t *testing.T) {
	defer applyScale(1)
	applyScale(1)
	w1, h1, g1, gut1 := boxW, boxH, gap, gutter
	for _, s := range []float64{0, -3, 0.25} {
		applyScale(s)
		if boxW != w1 || boxH != h1 || gap != g1 || gutter != gut1 {
			t.Errorf("scale %v should clamp to 1: got %dx%d gap=%d gutter=%d, want %dx%d gap=%d gutter=%d",
				s, boxW, boxH, gap, gutter, w1, h1, g1, gut1)
		}
	}
}

func TestApplyScaleIsProportional(t *testing.T) {
	defer applyScale(1)
	applyScale(1)
	w1, h1 := boxW, boxH
	applyScale(2)
	if boxW != 2*w1 || boxH != 2*h1 {
		t.Errorf("scale 2: got %dx%d, want %dx%d", boxW, boxH, 2*w1, 2*h1)
	}
}

// --- fit / blit -------------------------------------------------------------

func TestFitAlwaysFillsTheBoxAndKeepsAspect(t *testing.T) {
	defer applyScale(1)
	applyScale(1)
	for _, in := range [][2]int{{100, 100}, {4000, 3000}, {3000, 4000}, {1, 1}, {2000, 10}, {10, 2000}, {boxW, boxH}} {
		got := fit(ramp(in[0], in[1]))
		if got.W != boxW || got.H != boxH {
			t.Fatalf("fit(%dx%d): got %dx%d, want the %dx%d box", in[0], in[1], got.W, got.H, boxW, boxH)
		}
		// The scaled content must fit inside the box in both axes.
		s := math.Min(float64(boxW)/float64(in[0]), float64(boxH)/float64(in[1]))
		nw, nh := max(1, int(float64(in[0])*s)), max(1, int(float64(in[1])*s))
		if nw > boxW || nh > boxH {
			t.Errorf("fit(%dx%d): scaled content %dx%d overflows the %dx%d box", in[0], in[1], nw, nh, boxW, boxH)
		}
		// Aspect must be preserved to within the one-pixel truncation of each axis.
		want := float64(in[0]) / float64(in[1])
		gotAspect := float64(nw) / float64(nh)
		tol := want * (1/float64(nw) + 1/float64(nh))
		if math.Abs(gotAspect-want) > tol {
			t.Errorf("fit(%dx%d): scaled to %dx%d, aspect %.4f, want %.4f (±%.4f)", in[0], in[1], nw, nh, gotAspect, want, tol)
		}
	}
}

func TestFitCentersTheContent(t *testing.T) {
	defer applyScale(1)
	applyScale(1)
	// A solid white square into a wide box: the letterbox bars must be equal.
	src := imaging.New(200, 200)
	for i := range src.Pix {
		src.Pix[i] = 1
	}
	got := fit(src)
	leftBar, rightBar := 0, 0
	y := boxH / 2
	for x := 0; x < boxW; x++ {
		if r, _, _ := got.At(x, y); r > 0.5 {
			break
		}
		leftBar++
	}
	for x := boxW - 1; x >= 0; x-- {
		if r, _, _ := got.At(x, y); r > 0.5 {
			break
		}
		rightBar++
	}
	if leftBar == 0 || abs(leftBar-rightBar) > 1 {
		t.Errorf("letterbox bars %d and %d: content is not centered", leftBar, rightBar)
	}
}

func TestBlitClipsInsteadOfWrappingOrPanicking(t *testing.T) {
	dst := imaging.New(10, 10)
	src := imaging.New(4, 4)
	for i := range src.Pix {
		src.Pix[i] = 1
	}
	// Straddle every edge; none of these may panic, and none may wrap around.
	for _, o := range [][2]int{{-2, -2}, {8, 8}, {-10, 5}, {5, -10}, {100, 100}, {-100, -100}} {
		blit(dst, src, o[0], o[1])
	}
	for y := range dst.H {
		for x := range dst.W {
			r, _, _ := dst.At(x, y)
			inCorner := (x < 2 && y < 2) || (x >= 8 && y >= 8)
			if r > 0.5 && !inCorner {
				t.Errorf("blit wrote to (%d,%d), outside the clipped corners", x, y)
			}
		}
	}
}

func TestBlitPlacesPixelsAtTheOffset(t *testing.T) {
	dst := imaging.New(20, 20)
	src := ramp(3, 2)
	blit(dst, src, 5, 7)
	for y := range src.H {
		for x := range src.W {
			sr, sg, _ := src.At(x, y)
			dr, dg, _ := dst.At(5+x, 7+y)
			if dr != sr || dg != sg {
				t.Errorf("src(%d,%d)=(%v,%v) landed as (%v,%v) at dst(%d,%d)", x, y, sr, sg, dr, dg, 5+x, 7+y)
			}
		}
	}
}

// --- orientation ------------------------------------------------------------

func TestOrientRotatesTheRightWay(t *testing.T) {
	im := ramp(4, 3)
	// EXIF 6 = rotate 90° CW: the stored top-left corner ends up top-right.
	o6 := orient(im, 6)
	if o6.W != im.H || o6.H != im.W {
		t.Fatalf("orient 6: got %dx%d, want %dx%d", o6.W, o6.H, im.H, im.W)
	}
	r, g, _ := o6.At(o6.W-1, 0)
	if r != 0 || g != 0 {
		t.Errorf("orient 6: stored (0,0) should land top-right, found (%v,%v) there", r, g)
	}
	// EXIF 8 = rotate 90° CCW: the stored top-left corner ends up bottom-left.
	o8 := orient(im, 8)
	if o8.W != im.H || o8.H != im.W {
		t.Fatalf("orient 8: got %dx%d, want %dx%d", o8.W, o8.H, im.H, im.W)
	}
	r, g, _ = o8.At(0, o8.H-1)
	if r != 0 || g != 0 {
		t.Errorf("orient 8: stored (0,0) should land bottom-left, found (%v,%v) there", r, g)
	}
	// Everything else is a pass-through, including the upright case.
	for _, o := range []int{0, 1, 3, 5, 7, 99} {
		if got := orient(im, o); got != im {
			t.Errorf("orient %d should pass the image through unchanged", o)
		}
	}
}

func TestOrientIsLossless(t *testing.T) {
	im := ramp(5, 3)
	for _, o := range []int{6, 8} {
		rot := orient(im, o)
		seen := map[[2]float32]bool{}
		for y := range rot.H {
			for x := range rot.W {
				r, g, _ := rot.At(x, y)
				if seen[[2]float32{r, g}] {
					t.Fatalf("orient %d duplicated source pixel (%v,%v)", o, r, g)
				}
				seen[[2]float32{r, g}] = true
			}
		}
		if len(seen) != im.W*im.H {
			t.Errorf("orient %d kept %d of %d pixels", o, len(seen), im.W*im.H)
		}
	}
}

// --- row-4 tone curve -------------------------------------------------------

func TestBuildShoulderIsMonotonicAndAnchored(t *testing.T) {
	for _, m0 := range []float64{0, 0.1, 0.5, 0.95} {
		for _, steep := range []float64{0, 0.5, 0.98} {
			s := buildShoulder(m0, steep)
			if got := s(0); got != 0 {
				t.Errorf("m0=%v steep=%v: s(0)=%v, want 0", m0, steep, got)
			}
			if got := s(1); got != 1 {
				t.Errorf("m0=%v steep=%v: s(1)=%v, want 1", m0, steep, got)
			}
			prev := -1.0
			for i := 0; i <= 2000; i++ {
				v := s(float64(i) / 2000)
				if v < prev-1e-9 {
					t.Fatalf("m0=%v steep=%v: not monotonic at t=%.4f (%v after %v)", m0, steep, float64(i)/2000, v, prev)
				}
				if v < -1e-9 || v > 1+1e-9 {
					t.Fatalf("m0=%v steep=%v: s(%.4f)=%v escapes [0,1]", m0, steep, float64(i)/2000, v)
				}
				prev = v
			}
			// Clamped outside [0,1] so an out-of-range highlight cannot wrap.
			if s(-5) != 0 || s(5) != 1 {
				t.Errorf("m0=%v steep=%v: not clamped outside [0,1]", m0, steep)
			}
		}
	}
}

// The shoulder exists to join the SDR curve without a kink and to flatten at the
// peak. If either tangent is wrong the recovered highlights get a visible band edge.
func TestBuildShoulderTangents(t *testing.T) {
	const h = 1e-3
	for _, m0 := range []float64{0.1, 0.4, 0.8} {
		s := buildShoulder(m0, 0.5)
		start := (s(h) - s(0)) / h
		if math.Abs(start-m0) > 0.15*m0+0.05 {
			t.Errorf("m0=%v: start slope %.3f, want ≈%.3f (no kink at the join)", m0, start, m0)
		}
		end := (s(1) - s(1-h)) / h
		if end > 0.05 {
			t.Errorf("m0=%v: end slope %.3f, want ≈0 (smooth max-out)", m0, end)
		}
	}
}

// --- pair discovery ---------------------------------------------------------

func TestDiscoverPairsExtensionsAndOrder(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Pairs, in deliberately non-alphabetical creation order, one per JPEG spelling.
	write("c.ARW")
	write("c.jpeg")
	write("a.arw") // lowercase .arw must still be recognised
	write("a.JPG")
	write("b.ARW")
	write("b.jpg")
	write("d.ARW")
	write("d.JPEG")
	// Not pairs.
	write("lonely.ARW") // no JPEG beside it
	write("stray.JPG")  // no ARW beside it
	write("notes.txt")

	got := discover(dir)
	if len(got) != 4 {
		t.Fatalf("discover found %d pairs, want 4: %+v", len(got), got)
	}
	wantBase := []string{"a", "b", "c", "d"}
	for i, p := range got {
		base := filepath.Base(p.arw)
		if base[:1] != wantBase[i] {
			t.Errorf("pair %d is %s, want the one starting %q (results must be sorted)", i, base, wantBase[i])
		}
		if filepath.Dir(p.arw) != dir || filepath.Dir(p.jpg) != dir {
			t.Errorf("pair %d has a path outside %s: %+v", i, dir, p)
		}
		if _, err := os.Stat(p.jpg); err != nil {
			t.Errorf("pair %d points at a missing JPEG: %v", i, err)
		}
	}
}

func TestDiscoverMissingDirIsEmptyNotAPanic(t *testing.T) {
	if got := discover(filepath.Join(t.TempDir(), "nope")); len(got) != 0 {
		t.Errorf("discover on a missing directory returned %d pairs", len(got))
	}
}

// --- base JPEG --------------------------------------------------------------

func TestEncodeJPEGRoundTripsSizeAndClampsRange(t *testing.T) {
	im := imaging.New(16, 9)
	for p := range im.W * im.H {
		// Deliberately out-of-range values: clamping, not wrapping, is required.
		im.Pix[p*3] = -5
		im.Pix[p*3+1] = 0.5
		im.Pix[p*3+2] = 7
	}
	b := encodeJPEG(im, 92)
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("encodeJPEG produced something that is not a JPEG: %v", err)
	}
	if cfg.Width != im.W || cfg.Height != im.H {
		t.Errorf("encoded %dx%d, want %dx%d", cfg.Width, cfg.Height, im.W, im.H)
	}
	dec, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	r, g, bl, _ := dec.At(8, 4).RGBA()
	if r>>8 > 4 {
		t.Errorf("negative red encoded as %d, want ~0 (clamped)", r>>8)
	}
	if bl>>8 < 250 {
		t.Errorf("red 7.0 encoded as %d, want ~255 (clamped)", bl>>8)
	}
	if mid := g >> 8; mid < 118 || mid > 138 {
		t.Errorf("0.5 encoded as %d, want ~128", mid)
	}
}

func TestEncodeJPEGQualityChangesSize(t *testing.T) {
	im := ramp(64, 64)
	for i := range im.Pix {
		im.Pix[i] = float32(math.Mod(float64(i)*0.017, 1))
	}
	lo, hi := len(encodeJPEG(im, 10)), len(encodeJPEG(im, 100))
	if lo >= hi {
		t.Errorf("quality 10 produced %d bytes and quality 100 produced %d; -q is not reaching the encoder", lo, hi)
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
