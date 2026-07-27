package icc

import (
	"math"
	"strings"
	"testing"

	"github.com/invis/arw2uhdr/internal/color"
)

// The headline case: a real third-party profile, written by littleCMS in the v4
// layout this package never emits, must be identified correctly — and from its
// measurements, not its name.
//
// The description ("sRGB built-in") does contain a recognisable space name, so the
// test blanks it out and repeats the identification. A pass on the second run is
// due entirely to the colorants and the parametric curve.
func TestIdentifyRealLittleCMSProfileByMeasurement(t *testing.T) {
	raw := lcmsProfile(t)
	id, p, err := IdentifyBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	if id.Space != color.SRGB {
		t.Fatalf("identified as %v, want sRGB\n%s", id.Space, id)
	}
	if id.Confidence != Exact {
		t.Errorf("confidence = %v, want exact\n%s", id.Confidence, id)
	}
	if id.ChromaDelta > chromaExact || id.CurveDelta > curveExact {
		t.Errorf("deltas chroma %g curve %g exceed the exact tolerances", id.ChromaDelta, id.CurveDelta)
	}
	t.Logf("littleCMS sRGB: %s", id)
	t.Logf("   chroma delta %.7f, curve delta %.7f", id.ChromaDelta, id.CurveDelta)

	blank := append([]byte(nil), raw...)
	data, ok := p.TagData("desc")
	if !ok {
		t.Fatal("fixture has no desc tag")
	}
	// Find the desc tag in the copy by offset and blank its record count, which
	// leaves a structurally valid but empty mluc.
	for _, tag := range p.Tags {
		if tag.Sig == "desc" {
			clear(blank[tag.Offset+8 : tag.Offset+12])
		}
	}
	_ = data
	nameless, np, err := IdentifyBytes(blank)
	if err != nil {
		t.Fatal(err)
	}
	if np.Description() != "" {
		t.Fatalf("blanking the description did not work: still %q", np.Description())
	}
	if nameless.Space != color.SRGB || nameless.Confidence != Exact {
		t.Errorf("with no description the profile identified as %v (%v); identification "+
			"is relying on the name rather than the measurements\n%s",
			nameless.Space, nameless.Confidence, nameless)
	}
}

// Every profile this package writes must be readable back as the space it was
// written for, at Exact confidence. This is the round trip that keeps Build and
// Parse honest about each other.
func TestBuiltProfilesRoundTripThroughIdentify(t *testing.T) {
	for _, s := range color.Spaces() {
		b, err := Build(BuildOptions{Space: s})
		if err != nil {
			t.Fatalf("Build(%v): %v", s, err)
		}
		id, _, err := IdentifyBytes(b)
		if err != nil {
			t.Fatalf("IdentifyBytes(%v): %v", s, err)
		}
		if id.Space != s {
			t.Errorf("built %v, identified %v\n%s", s, id.Space, id)
			continue
		}
		if id.Confidence != Exact {
			t.Errorf("%v: confidence %v, want exact\n%s", s, id.Confidence, id)
		}
		t.Logf("%-12s chroma delta %.2e, curve delta %.2e", s, id.ChromaDelta, id.CurveDelta)
	}
}

// The two spaces that share sRGB's primaries and differ only in their curve must
// not be confused. This is the case a primaries-only matcher gets wrong.
func TestLinearSRGBIsNotConfusedWithSRGB(t *testing.T) {
	for _, s := range []color.Space{color.SRGB, color.LinearSRGB} {
		b, err := Build(BuildOptions{Space: s})
		if err != nil {
			t.Fatal(err)
		}
		id, _, err := IdentifyBytes(b)
		if err != nil {
			t.Fatal(err)
		}
		if id.Space != s {
			t.Errorf("built %v but identified %v; the tone curve was not used to separate them\n%s", s, id.Space, id)
		}
	}
}

// A profile whose primaries land on no known space must be reported as unknown.
// Reporting the nearest match would be exactly the silent assumption this package
// exists to remove.
func TestUnrecognisedGamutIsReportedUnknown(t *testing.T) {
	// ProPhoto RGB: a real, widely used space this package deliberately does not
	// model. Its green primary is far outside anything here.
	proPhoto := color.Primaries{
		R:     color.Chromaticity{X: 0.734699, Y: 0.265301},
		G:     color.Chromaticity{X: 0.159597, Y: 0.840403},
		B:     color.Chromaticity{X: 0.036598, Y: 0.000105},
		White: color.Chromaticity{X: 0.345704, Y: 0.358540}, // D50
	}
	b := synthProfile(t, proPhoto, color.SRGB, "Some Vendor Wide Gamut")
	id, _, err := IdentifyBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	if id.Space != color.Unknown || id.Confidence != None {
		t.Errorf("a ProPhoto-gamut profile identified as %v (%v); want unknown\n%s", id.Space, id.Confidence, id)
	}
	if !strings.Contains(id.String(), "beyond") {
		t.Errorf("evidence does not explain the rejection: %s", id)
	}
	t.Logf("%s", id)
}

// Right gamut, wrong curve is a real failure mode — a linear-light P3 profile is
// not Display P3 — and naming the space would misdescribe the file.
func TestMatchingGamutWithMismatchedCurveIsRefused(t *testing.T) {
	b := synthProfile(t, color.DisplayP3.Primaries(), color.BT2020, "Not Really P3")
	id, _, err := IdentifyBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	if id.Space != color.Unknown {
		t.Errorf("P3 primaries with a BT.2020 curve identified as %v; want unknown\n%s", id.Space, id)
	}
	if !strings.Contains(id.String(), "tone curve does not") {
		t.Errorf("evidence does not name the curve as the problem: %s", id)
	}
}

// A profile whose colour transform lives in lookup tables cannot be measured here.
// It must say so and fall back to its name rather than pretending.
func TestLUTProfileFallsBackToItsName(t *testing.T) {
	b, err := Build(BuildOptions{Space: color.SRGB, Description: "sRGB IEC61966-2.1"})
	if err != nil {
		t.Fatal(err)
	}
	b = append([]byte(nil), b...)
	copy(b[20:24], "Lab ") // a Lab PCS means an A2B/B2A profile
	id, _, err := IdentifyBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	if id.Space != color.SRGB {
		t.Errorf("identified as %v, want sRGB from the description\n%s", id.Space, id)
	}
	if id.Confidence != Named {
		t.Errorf("confidence = %v, want named: nothing was measured\n%s", id.Confidence, id)
	}
	if !math.IsNaN(id.ChromaDelta) {
		t.Errorf("ChromaDelta = %v, want NaN when nothing was measured", id.ChromaDelta)
	}
	if !strings.Contains(id.String(), "lookup tables") {
		t.Errorf("evidence does not say why measurement was skipped: %s", id)
	}
}

func TestDescriptionMatching(t *testing.T) {
	for _, c := range []struct {
		desc string
		want color.Space
	}{
		{"sRGB IEC61966-2.1", color.SRGB},
		{"sRGB", color.SRGB},
		{"Adobe RGB (1998)", color.AdobeRGB},
		{"AdobeRGB1998", color.AdobeRGB},
		{"Compatible with Adobe RGB (1998)", color.AdobeRGB},
		{"opRGB", color.AdobeRGB},
		{"Display P3", color.DisplayP3},
		{"Apple Display P3", color.DisplayP3},
		{"ITU-R BT.2020", color.BT2020},
		{"Rec2020", color.BT2020},
	} {
		got, ok := spaceFromText(c.desc)
		if !ok || got != c.want {
			t.Errorf("spaceFromText(%q) = %v, %v; want %v", c.desc, got, ok, c.want)
		}
	}
	for _, desc := range []string{"", "Custom", "Generic Monitor", "ProPhoto RGB", "EPSON Stylus Photo"} {
		if got, ok := spaceFromText(desc); ok {
			t.Errorf("spaceFromText(%q) = %v; want no match", desc, got)
		}
	}
}

// The description is corroboration, never the deciding vote when measurement is
// possible: a profile labelled sRGB but built on P3 colorants is a P3 profile.
func TestMeasurementOverridesAMisleadingDescription(t *testing.T) {
	b := synthProfile(t, color.DisplayP3.Primaries(), color.DisplayP3, "sRGB IEC61966-2.1")
	id, _, err := IdentifyBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	if id.Space != color.DisplayP3 {
		t.Errorf("identified as %v; the colorants say Display P3 regardless of the label\n%s", id.Space, id)
	}
	if id.Confidence != Exact {
		t.Errorf("confidence = %v, want exact", id.Confidence)
	}
}

// A profile for a real calibrated monitor sits near a standard space without
// landing on it. That deserves Close, not Exact and not Unknown.
func TestNearMissLandsAtCloseConfidence(t *testing.T) {
	p := color.SRGB.Primaries()
	p.R.X += 0.008
	p.G.Y -= 0.006
	b := synthProfile(t, p, color.SRGB, "Dell U2723QE Calibrated")
	id, _, err := IdentifyBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	if id.Space != color.SRGB || id.Confidence != Close {
		t.Errorf("a near-sRGB monitor profile gave %v (%v), want sRGB at close confidence\n%s",
			id.Space, id.Confidence, id)
	}
	t.Logf("%s", id)
}

func TestConfidenceOrderingAndNames(t *testing.T) {
	if None >= Named || Named >= Close || Close >= Exact {
		t.Error("Confidence constants are not ordered by increasing trust")
	}
	for c, want := range map[Confidence]string{None: "none", Named: "named", Close: "close", Exact: "exact", 200: "none"} {
		if got := c.String(); got != want {
			t.Errorf("Confidence(%d).String() = %q, want %q", c, got, want)
		}
	}
}

// Identification must always carry its reasoning, because the question a mis-coloured
// photograph raises is "what did the converter think this was, and why".
func TestIdentificationAlwaysCarriesEvidence(t *testing.T) {
	for name, b := range map[string][]byte{
		"real lcms":  lcmsProfile(t),
		"built sRGB": builtProfile(t),
	} {
		id, _, err := IdentifyBytes(b)
		if err != nil {
			t.Fatal(err)
		}
		if len(id.Evidence) == 0 {
			t.Errorf("%s: no evidence recorded", name)
		}
		s := id.String()
		if !strings.Contains(s, "primaries") || !strings.Contains(s, "curve") {
			t.Errorf("%s: evidence does not mention what was measured: %s", name, s)
		}
	}
	// Even total failure explains itself.
	id, _, err := IdentifyBytes([]byte("not a profile"))
	if err == nil {
		t.Fatal("IdentifyBytes accepted garbage")
	}
	if id.OK() || len(id.Evidence) == 0 {
		t.Errorf("a parse failure gave %v with no evidence", id)
	}
}

// synthProfile writes a profile with arbitrary primaries and an arbitrary transfer
// function, which Build deliberately cannot do: it only emits known spaces. The
// matcher has to be tested on inputs that are not one of those.
func synthProfile(t *testing.T, prim color.Primaries, curveOf color.Space, desc string) []byte {
	t.Helper()
	b, err := Build(BuildOptions{Space: curveOf, Description: desc})
	if err != nil {
		t.Fatal(err)
	}
	b = append([]byte(nil), b...)
	p, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	toD50 := prim.ToXYZD50()
	chad := color.Adapt(prim.WhiteXYZ(), color.D50)
	for i, v := range []color.XYZ{
		toD50.ApplyXYZ(color.XYZ{X: 1}),
		toD50.ApplyXYZ(color.XYZ{Y: 1}),
		toD50.ApplyXYZ(color.XYZ{Z: 1}),
	} {
		sig := []string{"rXYZ", "gXYZ", "bXYZ"}[i]
		data, ok := p.TagData(sig)
		if !ok {
			t.Fatalf("no %s tag to overwrite", sig)
		}
		writeXYZNumber(data[8:20], v)
	}
	data, ok := p.TagData("chad")
	if !ok {
		t.Fatal("no chad tag to overwrite")
	}
	copy(data, sf32TagBytes(chad))
	return b
}
