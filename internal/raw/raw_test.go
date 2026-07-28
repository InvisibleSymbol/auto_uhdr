// The pure-Go tests for this package: the option/constant contracts and the inset-crop
// geometry, none of which touch LibRaw. They run in both build modes. The tests that
// need a real develop are in decode_cgo_test.go (//go:build cgo), with the !cgo build's
// stub contract pinned in decode_nocgo_test.go.

package raw

import (
	"os"
	"path/filepath"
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
