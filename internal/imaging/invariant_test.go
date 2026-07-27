package imaging

import (
	"errors"
	"image"
	stdcolor "image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewEstablishesTheInvariant(t *testing.T) {
	for _, c := range []struct{ w, h int }{{0, 0}, {1, 1}, {7, 3}, {1, 4096}, {4096, 1}} {
		im := New(c.w, c.h)
		if err := im.Validate(); err != nil {
			t.Errorf("New(%d,%d): %v", c.w, c.h, err)
		}
		if im.W != c.w || im.H != c.h {
			t.Errorf("New(%d,%d) has dimensions %dx%d", c.w, c.h, im.W, im.H)
		}
	}
}

// TestNewClampsNegativeDimensions pins the one case where New used to be able to
// return a self-inconsistent image: w*h*3 for (-1,-1) is a positive 3, so the old
// code allocated three samples and labelled them a -1x-1 image.
func TestNewClampsNegativeDimensions(t *testing.T) {
	for _, c := range []struct{ w, h int }{{-1, -1}, {-1, 5}, {5, -1}, {-9, -9}} {
		im := New(c.w, c.h)
		if err := im.Validate(); err != nil {
			t.Errorf("New(%d,%d): %v", c.w, c.h, err)
		}
		if len(im.Pix) != 0 {
			t.Errorf("New(%d,%d) allocated %d samples", c.w, c.h, len(im.Pix))
		}
	}
}

func TestValidateNamesTheViolation(t *testing.T) {
	for _, c := range []struct {
		name string
		im   *Image
		want string
	}{
		{"nil", nil, "nil"},
		{"negative width", &Image{W: -1, H: 2}, "negative"},
		{"negative height", &Image{W: 2, H: -3}, "negative"},
		{"short buffer", &Image{W: 2, H: 2, Pix: make([]float32, 6)}, "Pix holds 6"},
		{"long buffer", &Image{W: 2, H: 2, Pix: make([]float32, 24)}, "Pix holds 24"},
		{"nil buffer with size", &Image{W: 1, H: 1}, "Pix holds 0"},
		{"dimensions overflow", &Image{W: math.MaxInt, H: math.MaxInt}, "overflow"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := c.im.Validate()
			if err == nil {
				t.Fatal("Validate() = nil, want an error")
			}
			if !errors.Is(err, ErrInvalidImage) {
				t.Errorf("error %v does not wrap ErrInvalidImage", err)
			}
			if msg := err.Error(); !strings.Contains(msg, c.want) {
				t.Errorf("error %q does not mention %q", msg, c.want)
			}
		})
	}
	// The well-formed empty image is valid, not an error: cropping to nothing is a
	// legitimate outcome and must be distinguishable from a corrupt struct.
	for _, im := range []*Image{{}, {W: 0, H: 5}, {W: 5, H: 0}, New(0, 0)} {
		if err := im.Validate(); err != nil {
			t.Errorf("Validate() of the empty %dx%d image: %v", im.W, im.H, err)
		}
	}
}

func TestNewCheckedReportsBadDimensions(t *testing.T) {
	for _, c := range []struct{ w, h int }{{-1, 1}, {1, -1}, {-1, -1}, {math.MaxInt, 2}, {1 << 40, 1 << 40}} {
		im, err := NewChecked(c.w, c.h)
		if err == nil {
			t.Errorf("NewChecked(%d,%d) succeeded, returning %dx%d", c.w, c.h, im.W, im.H)
			continue
		}
		if !errors.Is(err, ErrInvalidImage) {
			t.Errorf("NewChecked(%d,%d) error %v does not wrap ErrInvalidImage", c.w, c.h, err)
		}
		if im != nil {
			t.Errorf("NewChecked(%d,%d) returned an image alongside its error", c.w, c.h)
		}
	}
	for _, c := range []struct{ w, h int }{{0, 0}, {0, 4}, {4, 0}, {3, 5}} {
		im, err := NewChecked(c.w, c.h)
		if err != nil {
			t.Errorf("NewChecked(%d,%d): %v", c.w, c.h, err)
			continue
		}
		if err := im.Validate(); err != nil {
			t.Errorf("NewChecked(%d,%d) produced an invalid image: %v", c.w, c.h, err)
		}
	}
}

// TestMalformedImagesDegradeInsteadOfPanicking is the regression test for the
// failure mode that motivated all of this: a stage handed a zero-value or corrupt
// Image used to take the process down from inside a worker goroutine.
func TestMalformedImagesDegradeInsteadOfPanicking(t *testing.T) {
	cases := map[string]*Image{
		"nil":             nil,
		"zero value":      {},
		"empty allocated": New(0, 0),
		"zero width":      {W: 0, H: 4},
		"zero height":     {W: 4, H: 0},
		"short buffer":    {W: 4, H: 4, Pix: make([]float32, 3)},
		"negative dims":   {W: -2, H: -2, Pix: make([]float32, 12)},
		"nil pix":         {W: 4, H: 4},
	}
	for name, im := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panicked: %v", r)
				}
			}()
			if r, g, b := im.At(0, 0); r != 0 || g != 0 || b != 0 {
				t.Errorf("At(0,0) = %v,%v,%v, want black", r, g, b)
			}
			_, _, _ = im.At(-5, 1000)
			if r, g, b := im.SampleBilinear(1.5, 2.5); r != 0 || g != 0 || b != 0 {
				t.Errorf("SampleBilinear = %v,%v,%v, want black", r, g, b)
			}
			im.Set(0, 0, 1, 1, 1)
			im.Set(-1, -1, 1, 1, 1)

			out := im.Resize(8, 8)
			if err := out.Validate(); err != nil {
				t.Errorf("Resize produced an invalid image: %v", err)
			}
			for _, v := range out.Pix {
				if v != 0 {
					t.Errorf("Resize of a malformed source produced a non-zero sample %v", v)
					break
				}
			}

			cp := im.Clone()
			if im == nil {
				if cp != nil {
					t.Error("Clone of nil is not nil")
				}
			} else if err := cp.Validate(); err != nil {
				t.Errorf("Clone produced an invalid image: %v", err)
			}

			view := im.StdImage()
			_ = view.ColorModel()
			_ = view.Bounds()
			_ = view.At(0, 0)
			_ = view.At(-3, 99)

			if err := im.SavePNG8(filepath.Join(t.TempDir(), "x.png")); err == nil {
				// Only the well-formed empty images may legitimately succeed here.
				if verr := im.Validate(); verr != nil {
					t.Errorf("SavePNG8 accepted an image that Validate rejects: %v", verr)
				}
			}
		})
	}
}

// TestSampleBilinearRejectsNaN: a NaN coordinate arrives from a degenerate homography
// during registration, and int(NaN) is not defined to any useful value.
func TestSampleBilinearRejectsNaN(t *testing.T) {
	im := New(4, 4)
	for i := range im.Pix {
		im.Pix[i] = 0.5
	}
	nan := math.NaN()
	for _, c := range [][2]float64{{nan, 0}, {0, nan}, {nan, nan}} {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("SampleBilinear(%v,%v) panicked: %v", c[0], c[1], r)
			}
		}()
		if r, g, b := im.SampleBilinear(c[0], c[1]); r != 0 || g != 0 || b != 0 {
			t.Errorf("SampleBilinear(%v,%v) = %v,%v,%v, want black", c[0], c[1], r, g, b)
		}
	}
	// Infinities clamp to the border rather than producing garbage.
	if r, _, _ := im.SampleBilinear(math.Inf(1), math.Inf(1)); r != 0.5 {
		t.Errorf("SampleBilinear(+Inf,+Inf) = %v, want the clamped border 0.5", r)
	}
}

func TestBoxBlurRejectsDimensionsThatDoNotFit(t *testing.T) {
	src := make([]float64, 12) // 4x3
	for i := range src {
		src[i] = float64(i)
	}
	for _, c := range []struct{ w, h int }{{4, 3}, {100, 100}, {-4, 3}, {4, -3}, {0, 3}, {math.MaxInt, 2}} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("BoxBlurF(%dx%d over %d samples) panicked: %v", c.w, c.h, len(src), r)
				}
			}()
			out := BoxBlurF(src, c.w, c.h, 1, 1)
			if len(out) != len(src) {
				t.Errorf("BoxBlurF(%dx%d) returned %d samples, want %d", c.w, c.h, len(out), len(src))
			}
		}()
	}
	// The one case that does fit must actually blur.
	out := BoxBlurF(src, 4, 3, 1, 1)
	same := true
	for i := range out {
		if out[i] != src[i] {
			same = false
			break
		}
	}
	if same {
		t.Error("BoxBlurF over correct dimensions returned the input unchanged")
	}
}

func TestParallelHelpersToleranceOfNothingToDo(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panicked: %v", r)
		}
	}()
	ParallelBands(0, nil)
	ParallelBands(-4, func(int, int) { t.Error("fn ran for a negative n") })
	ParallelBands(8, nil)
	ParallelRows(0, nil)
	ParallelRows(8, nil)
}

// --- the standard-library bridge ---

func TestStdImageViewMatchesTheImage(t *testing.T) {
	im := New(3, 2)
	for y := range im.H {
		for x := range im.W {
			im.Set(x, y, float32(x)/2, float32(y), float32(x*y)/4)
		}
	}
	v := im.StdImage()

	var _ image.Image = v // the whole point of the type

	if got, want := v.Bounds(), image.Rect(0, 0, 3, 2); got != want {
		t.Errorf("Bounds() = %v, want %v", got, want)
	}
	for y := range im.H {
		for x := range im.W {
			r, g, b := im.At(x, y)
			c, ok := v.At(x, y).(RGBFloat)
			if !ok {
				t.Fatalf("At(%d,%d) returned %T, want RGBFloat", x, y, v.At(x, y))
			}
			if c.R != r || c.G != g || c.B != b {
				t.Errorf("At(%d,%d) = %+v, want %v,%v,%v", x, y, c, r, g, b)
			}
		}
	}
	// Out of bounds clamps, like Image.At.
	if v.At(-1, -1) != v.At(0, 0) || v.At(99, 99) != v.At(2, 1) {
		t.Error("the view does not clamp out-of-bounds reads the way Image.At does")
	}
	// It is a view, not a copy.
	im.Set(0, 0, 9, 9, 9)
	if c := v.At(0, 0).(RGBFloat); c.R != 9 {
		t.Errorf("the view did not see a write to the underlying image: %+v", c)
	}
}

func TestRGBFloatClampsOnlyAtTheInterfaceBoundary(t *testing.T) {
	for _, c := range []struct {
		in         RGBFloat
		r, g, b, a uint32
	}{
		{RGBFloat{0, 0, 0}, 0, 0, 0, 0xffff},
		{RGBFloat{1, 1, 1}, 0xffff, 0xffff, 0xffff, 0xffff},
		{RGBFloat{0.5, 0.5, 0.5}, 32768, 32768, 32768, 0xffff},
		{RGBFloat{4, -1, 0}, 0xffff, 0, 0, 0xffff},
		{RGBFloat{float32(math.NaN()), 0, 0}, 0, 0, 0, 0xffff},
	} {
		r, g, b, a := c.in.RGBA()
		if r != c.r || g != c.g || b != c.b || a != c.a {
			t.Errorf("%+v.RGBA() = %d,%d,%d,%d, want %d,%d,%d,%d",
				c.in, r, g, b, a, c.r, c.g, c.b, c.a)
		}
	}
	// The float value itself survives: nothing clamps until RGBA is called.
	hdr := RGBFloat{4, -1, 0}
	if got := RGBFloatModel.Convert(hdr); got != stdcolor.Color(hdr) {
		t.Errorf("RGBFloatModel.Convert(%+v) = %+v, want it untouched", hdr, got)
	}
}

func TestFromStdImageReadsEveryStandardType(t *testing.T) {
	// A 2x2 with a known 8-bit pattern, expressed in three standard image types.
	want := [4][3]float32{
		{1, 0, 0}, {0, 1, 0},
		{0, 0, 1}, {1, 1, 1},
	}
	rgba := image.NewRGBA(image.Rect(0, 0, 2, 2))
	nrgba := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	gray := image.NewGray(image.Rect(0, 0, 2, 2))
	px := []stdcolor.RGBA{{R: 255, A: 255}, {G: 255, A: 255}, {B: 255, A: 255}, {R: 255, G: 255, B: 255, A: 255}}
	for i, c := range px {
		x, y := i%2, i/2
		rgba.SetRGBA(x, y, c)
		nrgba.SetNRGBA(x, y, stdcolor.NRGBA{R: c.R, G: c.G, B: c.B, A: 255})
		gray.SetGray(x, y, stdcolor.Gray{Y: c.R})
	}

	for _, src := range []image.Image{rgba, nrgba} {
		im, err := FromStdImage(src)
		if err != nil {
			t.Fatalf("%T: %v", src, err)
		}
		if err := im.Validate(); err != nil {
			t.Fatalf("%T produced an invalid image: %v", src, err)
		}
		for i, w := range want {
			r, g, b := im.At(i%2, i/2)
			for ch, pair := range [][2]float32{{r, w[0]}, {g, w[1]}, {b, w[2]}} {
				if math.Abs(float64(pair[0]-pair[1])) > 1e-6 {
					t.Errorf("%T pixel %d channel %d = %v, want %v", src, i, ch, pair[0], pair[1])
				}
			}
		}
	}

	// Gray is single-channel, so every output channel takes the grey level.
	im, err := FromStdImage(gray)
	if err != nil {
		t.Fatal(err)
	}
	if r, g, b := im.At(0, 0); r != 1 || g != 1 || b != 1 {
		t.Errorf("Gray 255 converted to %v,%v,%v, want white", r, g, b)
	}
	if r, _, _ := im.At(0, 1); r != 0 {
		t.Errorf("Gray 0 converted to %v, want black", r)
	}
}

// TestFromStdImageNormalisesBoundsOrigin: image.Image is allowed to start anywhere,
// and a sub-image usually does. Reading it as if it started at the origin silently
// samples the wrong pixels, or reads out of bounds.
func TestFromStdImageNormalisesBoundsOrigin(t *testing.T) {
	full := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			full.SetRGBA(x, y, stdcolor.RGBA{R: uint8(x * 32), G: uint8(y * 32), A: 255})
		}
	}
	sub := full.SubImage(image.Rect(3, 5, 6, 7))
	im, err := FromStdImage(sub)
	if err != nil {
		t.Fatal(err)
	}
	if im.W != 3 || im.H != 2 {
		t.Fatalf("sub-image converted to %dx%d, want 3x2", im.W, im.H)
	}
	// im(0,0) must be full(3,5).
	r, g, _ := im.At(0, 0)
	if wantR, wantG := float32(3*32)/255, float32(5*32)/255; math.Abs(float64(r-wantR)) > 2e-3 || math.Abs(float64(g-wantG)) > 2e-3 {
		t.Errorf("sub-image origin holds %v,%v, want %v,%v (i.e. full(3,5))", r, g, wantR, wantG)
	}
}

func TestFromStdImageRoundTripsOurOwnViewExactly(t *testing.T) {
	im := New(5, 3)
	for i := range im.Pix {
		// Deliberately outside [0,1] in both directions: the point of RGBFloat is
		// that a round trip does not clamp HDR samples.
		im.Pix[i] = float32(i)*0.37 - 3
	}
	back, err := FromStdImage(im.StdImage())
	if err != nil {
		t.Fatal(err)
	}
	if back.W != im.W || back.H != im.H {
		t.Fatalf("round trip gave %dx%d, want %dx%d", back.W, back.H, im.W, im.H)
	}
	for i := range im.Pix {
		if back.Pix[i] != im.Pix[i] {
			t.Fatalf("sample %d round-tripped as %v, want %v (exactly)", i, back.Pix[i], im.Pix[i])
		}
	}
}

func TestFromStdImageRejectsNilAndAcceptsEmpty(t *testing.T) {
	if _, err := FromStdImage(nil); !errors.Is(err, ErrInvalidImage) {
		t.Errorf("FromStdImage(nil) error = %v, want ErrInvalidImage", err)
	}
	im, err := FromStdImage(image.NewRGBA(image.Rect(0, 0, 0, 0)))
	if err != nil {
		t.Fatalf("empty image: %v", err)
	}
	if err := im.Validate(); err != nil || im.W != 0 || im.H != 0 {
		t.Errorf("empty image converted to %dx%d: %v", im.W, im.H, err)
	}
}

// TestStdViewEncodesThroughTheStandardLibrary is the end-to-end claim: the adapter is
// good enough for image/png, which walks Bounds and calls At and ColorModel exactly
// as any other consumer would.
func TestStdViewEncodesThroughTheStandardLibrary(t *testing.T) {
	im := New(4, 3)
	for y := range im.H {
		for x := range im.W {
			im.Set(x, y, float32(x)/3, float32(y)/2, 0.25)
		}
	}
	path := filepath.Join(t.TempDir(), "view.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, im.StdImage()); err != nil {
		_ = f.Close()
		t.Fatalf("png.Encode of the view: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := LoadImage(path)
	if err != nil {
		t.Fatalf("reading it back: %v", err)
	}
	if got.W != im.W || got.H != im.H {
		t.Fatalf("round trip gave %dx%d, want %dx%d", got.W, got.H, im.W, im.H)
	}
	// PNG is 16-bit here, but the encoder decides; allow one 8-bit code.
	for i := range im.Pix {
		if d := math.Abs(float64(got.Pix[i] - im.Pix[i])); d > 1.0/255 {
			t.Errorf("sample %d survived the PNG round trip as %v, want %v (delta %g)",
				i, got.Pix[i], im.Pix[i], d)
		}
	}
}
