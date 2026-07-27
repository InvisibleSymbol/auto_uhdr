package raw

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// samplePath resolves a sample ARW. The package lives at <module>/internal/raw and
// `samples` is a sibling of the module root, so exactly three ".." are needed;
// TestSamplePathIsRepoSibling pins that so a wrong depth cannot turn the sample-based
// tests below into permanent silent skips.
func samplePath(name string) string {
	return filepath.Join("..", "..", "..", "samples", name)
}

func TestSamplePathIsRepoSibling(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	modRoot := wd
	for {
		if _, err := os.Stat(filepath.Join(modRoot, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(modRoot)
		if parent == modRoot {
			t.Fatalf("no go.mod found above %s", wd)
		}
		modRoot = parent
	}
	got, err := filepath.Abs(samplePath("DSC01617.ARW"))
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	if want := filepath.Join(filepath.Dir(modRoot), "samples", "DSC01617.ARW"); got != want {
		t.Fatalf("samplePath resolves to %s, want %s", got, want)
	}
}

// sampleARW returns a decodable sample, skipping with a clear reason if absent.
func sampleARW(t *testing.T) string {
	t.Helper()
	p := samplePath("DSC01617.ARW")
	if _, err := os.Stat(p); err != nil {
		t.Skipf("sample ARW not present at %s (%v); LibRaw itself is available, "+
			"since this cgo package built and linked", p, err)
	}
	return p
}

// The Demosaic* constants are LibRaw's user_qual values, not an internal enum: they
// are written straight into lr.params.user_qual. If one drifts, decodes silently use
// a different algorithm, so the exact numbers are the contract.
func TestDemosaicConstantsAreLibRawUserQual(t *testing.T) {
	want := map[string]int{
		"DemosaicLinear": 0, "DemosaicVNG": 1, "DemosaicPPG": 2,
		"DemosaicAHD": 3, "DemosaicDCB": 4, "DemosaicDHT": 11,
	}
	got := map[string]int{
		"DemosaicLinear": DemosaicLinear, "DemosaicVNG": DemosaicVNG, "DemosaicPPG": DemosaicPPG,
		"DemosaicAHD": DemosaicAHD, "DemosaicDCB": DemosaicDCB, "DemosaicDHT": DemosaicDHT,
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s = %d, want LibRaw user_qual %d", name, got[name], w)
		}
	}
	seen := map[int]string{}
	for name, v := range got {
		if prev, dup := seen[v]; dup {
			t.Errorf("%s and %s share value %d", prev, name, v)
		}
		seen[v] = name
	}
}

// Likewise the Color* constants are LibRaw's output_color values.
func TestColorConstantsAreLibRawOutputColor(t *testing.T) {
	want := map[string]int{
		"ColorRaw": 0, "ColorSRGB": 1, "ColorAdobe": 2,
		"ColorWide": 3, "ColorProPho": 4, "ColorXYZ": 5,
	}
	got := map[string]int{
		"ColorRaw": ColorRaw, "ColorSRGB": ColorSRGB, "ColorAdobe": ColorAdobe,
		"ColorWide": ColorWide, "ColorProPho": ColorProPho, "ColorXYZ": ColorXYZ,
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s = %d, want LibRaw output_color %d", name, got[name], w)
		}
	}
}

// DefaultOpts is what the whole pipeline decodes with; each field is load-bearing.
func TestDefaultOpts(t *testing.T) {
	o := DefaultOpts()
	checks := []struct {
		name      string
		got, want any
		why       string
	}{
		{"Linear", o.Linear, false, "default decode carries LibRaw's display gamma; HDR stages opt in"},
		{"UseCameraWB", o.UseCameraWB, true, "must match the camera JPEG's as-shot white balance"},
		{"OutputColor", o.OutputColor, ColorSRGB, "the JPEG the RAW is compared against is sRGB"},
		{"Demosaic", o.Demosaic, DemosaicAHD, "AHD is the documented default"},
		{"Highlight", o.Highlight, 0, "0 = clip"},
		{"Flip", o.Flip, 0, "sensor-native; anything else misaligns portrait frames against their JPEG"},
		{"HalfSize", o.HalfSize, false, "full resolution by default"},
		{"NoAutoScale", o.NoAutoScale, false, "auto scaling on by default"},
		{"ApplyInsetCrop", o.ApplyInsetCrop, true, "the decode must cover the same area as the camera JPEG"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("DefaultOpts().%s = %v, want %v (%s)", c.name, c.got, c.want, c.why)
		}
	}
}

// Every failure mode LibRaw can be handed at the file level. LibRaw does not
// distinguish between them - all four surface as the same open_file errno - but
// Decode must return an error and no image rather than panicking or half-succeeding.
func TestDecodeFileErrors(t *testing.T) {
	tmp := t.TempDir()
	junk := filepath.Join(tmp, "notaraw.txt")
	if err := os.WriteFile(junk, []byte("this is plain text, not a raw file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(tmp, "empty.arw")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, path string }{
		{"missing file", filepath.Join(tmp, "does-not-exist.ARW")},
		{"directory", tmp},
		{"non-raw file", junk},
		{"empty file", empty},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			im, meta, err := Decode(c.path, DefaultOpts())
			if err == nil {
				t.Fatalf("Decode(%s) succeeded, want an error", c.name)
			}
			if im != nil || meta != nil {
				t.Errorf("Decode(%s) returned image=%v meta=%v alongside the error", c.name, im != nil, meta != nil)
			}
			if !strings.Contains(err.Error(), "open_file") {
				t.Errorf("error %q does not name the failing LibRaw stage", err)
			}
		})
	}
}

// A real decode of a real ARW: dimensions, metadata, and that the pixel data is
// finite, in range, and actually a photograph rather than a flat or empty buffer.
func TestDecodeSampleARW(t *testing.T) {
	arw := sampleARW(t)
	o := DefaultOpts()
	o.HalfSize = true // ~0.4s instead of ~2.7s; geometry and metadata are unaffected
	im, meta, err := Decode(arw, o)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	// DSC01617.ARW decodes to 5496x3672 and its vendor inset crop is 5472x3648;
	// half-size halves both, so the cropped half-size decode is 2736x1824.
	if im.W != 2736 || im.H != 1824 {
		t.Errorf("half-size dims = %dx%d, want 2736x1824", im.W, im.H)
	}
	if len(im.Pix) != im.W*im.H*3 {
		t.Fatalf("len(Pix)=%d, want W*H*3=%d", len(im.Pix), im.W*im.H*3)
	}
	if meta.Make != "Sony" || meta.Model != "DSC-RX100M7A" {
		t.Errorf("meta camera = %q %q, want Sony DSC-RX100M7A", meta.Make, meta.Model)
	}
	if meta.Colors != 3 {
		t.Errorf("meta.Colors = %d, want 3", meta.Colors)
	}
	if meta.Bits != 16 {
		t.Errorf("meta.Bits = %d, want 16 (output_bps is forced to 16)", meta.Bits)
	}
	if meta.Width != im.W || meta.Height != im.H {
		t.Errorf("meta %dx%d disagrees with image %dx%d", meta.Width, meta.Height, im.W, im.H)
	}

	// Finite, in [0,1], and not degenerate: a real frame has spread and colour.
	var sum, sumSq float64
	var chanSum [3]float64
	mn, mx := math.Inf(1), math.Inf(-1)
	for i, v := range im.Pix {
		d := float64(v)
		if math.IsNaN(d) || math.IsInf(d, 0) {
			t.Fatalf("non-finite pixel at %d: %v", i, v)
		}
		if d < 0 || d > 1 {
			t.Fatalf("pixel %d out of [0,1]: %v", i, v)
		}
		sum += d
		sumSq += d * d
		chanSum[i%3] += d
	}
	n := float64(len(im.Pix))
	mean := sum / n
	std := math.Sqrt(math.Max(sumSq/n-mean*mean, 0))
	for _, v := range im.Pix {
		mn = math.Min(mn, float64(v))
		mx = math.Max(mx, float64(v))
	}
	t.Logf("mean=%.5f std=%.5f min=%.5f max=%.5f chanMeans=[%.5f %.5f %.5f]",
		mean, std, mn, mx, chanSum[0]/(n/3), chanSum[1]/(n/3), chanSum[2]/(n/3))
	if mean <= 0.001 || mean >= 0.999 {
		t.Errorf("mean %.5f: image is blank or blown out", mean)
	}
	if std < 0.01 {
		t.Errorf("std %.5f: image is flat, not a photograph", std)
	}
	if mx-mn < 0.5 {
		t.Errorf("range [%.5f,%.5f] too narrow for a real frame", mn, mx)
	}
	// Camera white balance is applied, so the channels must not be identical.
	if chanSum[0] == chanSum[1] && chanSum[1] == chanSum[2] {
		t.Error("all three channel means identical: colour was not reconstructed")
	}
}

// HalfSize must halve both axes and nothing else about the frame.
func TestHalfSizeHalvesDimensions(t *testing.T) {
	if testing.Short() {
		t.Skip("full-size decode takes ~2.7s")
	}
	arw := sampleARW(t)
	half := DefaultOpts()
	half.HalfSize = true
	hi, _, err := Decode(arw, half)
	if err != nil {
		t.Fatalf("half decode: %v", err)
	}
	fi, fm, err := Decode(arw, DefaultOpts())
	if err != nil {
		t.Fatalf("full decode: %v", err)
	}
	if fi.W != 5472 || fi.H != 3648 {
		t.Errorf("full dims = %dx%d, want the 5472x3648 inset crop", fi.W, fi.H)
	}
	if fm.Width != fi.W || fm.Height != fi.H {
		t.Errorf("meta %dx%d disagrees with image %dx%d", fm.Width, fm.Height, fi.W, fi.H)
	}
	if hi.W != fi.W/2 || hi.H != fi.H/2 {
		t.Errorf("half dims = %dx%d, want half of %dx%d", hi.W, hi.H, fi.W, fi.H)
	}
}

// Opts.Flip is LibRaw's user_flip. The default of 0 keeps the sensor-native
// orientation so the decode lines up with the camera JPEG, which carries an EXIF flag
// rather than rotated pixels; a 90-degree flip must swap the axes.
func TestFlipControlsOrientation(t *testing.T) {
	arw := sampleARW(t)
	o := DefaultOpts()
	o.HalfSize = true
	native, _, err := Decode(arw, o)
	if err != nil {
		t.Fatalf("native decode: %v", err)
	}
	o.Flip = 6 // 90 degrees CW
	rot, _, err := Decode(arw, o)
	if err != nil {
		t.Fatalf("flipped decode: %v", err)
	}
	if rot.W != native.H || rot.H != native.W {
		t.Errorf("Flip=6 gave %dx%d, want the axes of %dx%d swapped",
			rot.W, rot.H, native.W, native.H)
	}
}

// Opts.Linear must actually change the transfer curve (gamma 1.0 vs LibRaw's default).
func TestLinearChangesTransferCurve(t *testing.T) {
	arw := sampleARW(t)
	o := DefaultOpts()
	o.HalfSize = true
	gamma, _, err := Decode(arw, o)
	if err != nil {
		t.Fatalf("gamma decode: %v", err)
	}
	o.Linear = true
	lin, _, err := Decode(arw, o)
	if err != nil {
		t.Fatalf("linear decode: %v", err)
	}
	if len(lin.Pix) != len(gamma.Pix) {
		t.Fatalf("length mismatch: %d vs %d", len(lin.Pix), len(gamma.Pix))
	}
	var maxDiff float64
	var linSum, gamSum float64
	for i := range lin.Pix {
		maxDiff = math.Max(maxDiff, math.Abs(float64(lin.Pix[i]-gamma.Pix[i])))
		linSum += float64(lin.Pix[i])
		gamSum += float64(gamma.Pix[i])
	}
	t.Logf("maxDiff=%.4f linearMean=%.5f gammaMean=%.5f", maxDiff,
		linSum/float64(len(lin.Pix)), gamSum/float64(len(gamma.Pix)))
	if maxDiff < 0.01 {
		t.Errorf("Linear made no difference (maxDiff=%.6f); the gamm[] params are not reaching LibRaw", maxDiff)
	}
	// Gamma encoding lifts midtones, so the display-gamma decode must be brighter.
	if gamSum <= linSum {
		t.Errorf("gamma mean %.5f not above linear mean %.5f", gamSum/float64(len(gamma.Pix)), linSum/float64(len(lin.Pix)))
	}
}

// Opts.Demosaic must reach LibRaw's user_qual: different algorithms must give
// different pixels, and the same algorithm must be deterministic.
//
// This has to run at full size. LibRaw's half_size path reads the Bayer quads
// directly and never demosaics, so at HalfSize every user_qual value produces
// byte-identical output (measured: max difference 0.000000 between AHD and Linear).
func TestDemosaicOptionReachesLibRaw(t *testing.T) {
	if testing.Short() {
		t.Skip("three full-size decodes take ~8s")
	}
	arw := sampleARW(t)
	dec := func(q int) []float32 {
		t.Helper()
		o := DefaultOpts()
		o.Demosaic = q
		im, _, err := Decode(arw, o)
		if err != nil {
			t.Fatalf("Decode with Demosaic=%d: %v", q, err)
		}
		return im.Pix
	}
	ahd := dec(DemosaicAHD)
	vng := dec(DemosaicVNG)
	var maxDiff, meanDiff float64
	for i := range ahd {
		d := math.Abs(float64(ahd[i] - vng[i]))
		maxDiff = math.Max(maxDiff, d)
		meanDiff += d
	}
	meanDiff /= float64(len(ahd))
	t.Logf("AHD vs VNG: max=%.6f mean=%.8f", maxDiff, meanDiff)
	if maxDiff < 0.01 {
		t.Errorf("AHD and VNG produced the same pixels (max diff %.8f); Demosaic is not reaching user_qual", maxDiff)
	}

	ahd2 := dec(DemosaicAHD)
	for i := range ahd {
		if ahd[i] != ahd2[i] {
			t.Fatalf("two AHD decodes differ at %d: %v vs %v", i, ahd[i], ahd2[i])
		}
	}
}

// mapInset is pure geometry, so it can be pinned exactly without a decode. The RX100
// numbers are what LibRaw reports for the samples: a 5504x3672 sensor readout with a
// 5496x3672 decoded frame at zero margins and a 5472x3648 inset crop at (12,12).
func TestMapInset(t *testing.T) {
	rx100 := frameGeom{RawW: 5504, RawH: 3672, FullW: 5496, FullH: 3672, OutW: 5496, OutH: 3672}
	inset := Rect{X: 12, Y: 12, W: 5472, H: 3648}
	cases := []struct {
		name  string
		geom  frameGeom
		inset Rect
		want  Rect
	}{
		{"full size, no flip", rx100, inset, Rect{X: 12, Y: 12, W: 5472, H: 3648}},
		{
			// half_size shrinks the returned frame but not raw_inset_crops.
			"half size", func() frameGeom { g := rx100; g.OutW, g.OutH = 2748, 1836; return g }(),
			inset, Rect{X: 6, Y: 6, W: 2736, H: 1824},
		},
		{
			"flip 3 (180)", func() frameGeom { g := rx100; g.Flip = 3; return g }(),
			// Symmetric borders, so a 180-degree turn leaves the rectangle where it was.
			inset, Rect{X: 12, Y: 12, W: 5472, H: 3648},
		},
		{
			"flip 6 (90 CW)", func() frameGeom { g := rx100; g.Flip, g.OutW, g.OutH = 6, 3672, 5496; return g }(),
			inset, Rect{X: 12, Y: 12, W: 3648, H: 5472},
		},
		{
			"flip 5 (90 CCW)", func() frameGeom { g := rx100; g.Flip, g.OutW, g.OutH = 5, 3672, 5496; return g }(),
			inset, Rect{X: 12, Y: 12, W: 3648, H: 5472},
		},
		{
			// Asymmetric margins and an off-centre crop: the only case that can tell
			// a correct flip from a lucky one.
			"flip 6, off-centre crop",
			frameGeom{RawW: 100, RawH: 80, Left: 4, Top: 2, FullW: 90, FullH: 70, Flip: 6, OutW: 70, OutH: 90},
			Rect{X: 14, Y: 12, W: 60, H: 50},
			// In frame coordinates the crop is (10,10)+60x50, so rows 10..59 and
			// columns 10..69. A clockwise turn sends source row r to column 69-r and
			// source column c to row c: columns 10..59, rows 10..69.
			Rect{X: 10, Y: 10, W: 50, H: 60},
		},
		{
			"non-zero margins",
			frameGeom{RawW: 100, RawH: 80, Left: 4, Top: 2, FullW: 90, FullH: 70, OutW: 90, OutH: 70},
			Rect{X: 14, Y: 12, W: 60, H: 50}, Rect{X: 10, Y: 10, W: 60, H: 50},
		},
		{"absent (0xffff sentinel)", rx100, Rect{X: 0xffff, Y: 0xffff, W: 5472, H: 3648}, Rect{}},
		{"absent (zero size)", rx100, Rect{}, Rect{}},
		{"outside the sensor", rx100, Rect{X: 12, Y: 12, W: 5500, H: 3648}, Rect{}},
		{"implausibly small", rx100, Rect{X: 12, Y: 12, W: 2000, H: 3648}, Rect{}},
		{"degenerate frame", frameGeom{RawW: 5504, RawH: 3672}, inset, Rect{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.geom.mapInset(c.inset); got != c.want {
				t.Errorf("mapInset(%+v) on %+v = %+v, want %+v", c.inset, c.geom, got, c.want)
			}
		})
	}
}

// Whatever mapInset returns must be a rectangle that can actually be copied out of
// the returned frame: the crop loop in Decode indexes the buffer without further
// bounds checks.
func TestMapInsetStaysInsideTheFrame(t *testing.T) {
	for flip := range 8 {
		for _, half := range []bool{false, true} {
			g := frameGeom{RawW: 5504, RawH: 3672, FullW: 5496, FullH: 3672, Flip: flip}
			g.OutW, g.OutH = g.FullW, g.FullH
			if half {
				g.OutW, g.OutH = 2748, 1836
			}
			if flip&4 != 0 {
				g.OutW, g.OutH = g.OutH, g.OutW
			}
			got := g.mapInset(Rect{X: 12, Y: 12, W: 5472, H: 3648})
			if got.Empty() {
				t.Errorf("flip=%d half=%v: no crop", flip, half)
				continue
			}
			if got.X < 0 || got.Y < 0 || got.X+got.W > g.OutW || got.Y+got.H > g.OutH {
				t.Errorf("flip=%d half=%v: %+v escapes the %dx%d frame", flip, half, got, g.OutW, g.OutH)
			}
			// A flip is a rigid motion: the area must survive it.
			if got.W*got.H != 5472*3648/map[bool]int{false: 1, true: 4}[half] {
				t.Errorf("flip=%d half=%v: %+v has the wrong area", flip, half, got)
			}
		}
	}
}

// The point of the crop: the decode must come out at exactly the camera JPEG's pixel
// dimensions, so that resizing it onto the JPEG grid is a no-op rather than a stretch.
func TestInsetCropMatchesTheCameraJPEG(t *testing.T) {
	arw := sampleARW(t)
	o := DefaultOpts()
	o.HalfSize = true
	cropped, cm, err := Decode(arw, o)
	if err != nil {
		t.Fatalf("cropped decode: %v", err)
	}
	o.ApplyInsetCrop = false
	full, fm, err := Decode(arw, o)
	if err != nil {
		t.Fatalf("full decode: %v", err)
	}

	// DSC01617.ARW's JPEG is 5472x3648; halved that is 2736x1824.
	if cropped.W != 2736 || cropped.H != 1824 {
		t.Errorf("cropped dims = %dx%d, want 2736x1824 (half the camera JPEG)", cropped.W, cropped.H)
	}
	if full.W != 2748 || full.H != 1836 {
		t.Errorf("uncropped dims = %dx%d, want 2748x1836", full.W, full.H)
	}
	if !cm.InsetCropApplied || fm.InsetCropApplied {
		t.Errorf("InsetCropApplied = %v (cropped) / %v (uncropped), want true/false",
			cm.InsetCropApplied, fm.InsetCropApplied)
	}
	// The rectangle is reported the same either way: it describes the decoded frame,
	// not the returned one.
	want := Rect{X: 6, Y: 6, W: 2736, H: 1824}
	if cm.InsetCrop != want || fm.InsetCrop != want {
		t.Errorf("InsetCrop = %+v / %+v, want %+v", cm.InsetCrop, fm.InsetCrop, want)
	}
	if cm.FullWidth != full.W || cm.FullHeight != full.H {
		t.Errorf("cropped meta Full = %dx%d, want the uncropped %dx%d",
			cm.FullWidth, cm.FullHeight, full.W, full.H)
	}
	if cm.Width != cropped.W || cm.Height != cropped.H {
		t.Errorf("meta %dx%d disagrees with image %dx%d", cm.Width, cm.Height, cropped.W, cropped.H)
	}

	// And the crop must be a plain window on the full decode, not a resample: every
	// pixel has to match bit for bit.
	for y := range cropped.H {
		for x := range cropped.W {
			r, g, b := cropped.At(x, y)
			fr, fg, fb := full.At(x+want.X, y+want.Y)
			if r != fr || g != fg || b != fb {
				t.Fatalf("pixel (%d,%d) = %v,%v,%v but full (%d,%d) = %v,%v,%v",
					x, y, r, g, b, x+want.X, y+want.Y, fr, fg, fb)
			}
		}
	}
}

// Meta.LinearLimit is only meaningful for highlight mode 2; every other mode leaves
// the develop linear all the way to full scale.
func TestLinearLimit(t *testing.T) {
	arw := sampleARW(t)
	dec := func(highlight int) *Meta {
		t.Helper()
		o := DefaultOpts()
		o.Linear, o.HalfSize, o.Highlight = true, true, highlight
		_, m, err := Decode(arw, o)
		if err != nil {
			t.Fatalf("Decode with Highlight=%d: %v", highlight, err)
		}
		return m
	}
	blend := dec(2).LinearLimit
	t.Logf("Highlight=2 LinearLimit=%.5f", blend)
	// Measured across the seven RX100M7A samples: 0.43024 to 0.48855. The bound is
	// wider than that so a different scene does not fail the test, but tight enough
	// that a wrong formula (e.g. reporting 1.0, or the un-normalised clip) shows up.
	if blend < 0.3 || blend > 0.7 {
		t.Errorf("Highlight=2 LinearLimit = %.5f, want the measured 0.43-0.49 range", blend)
	}
	for _, hl := range []int{0, 1, 3, 5} {
		if got := dec(hl).LinearLimit; got != 1 {
			t.Errorf("Highlight=%d LinearLimit = %.5f, want 1 (nothing above it is rescaled)", hl, got)
		}
	}
}
