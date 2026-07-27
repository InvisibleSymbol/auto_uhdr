package color

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestSpaceZeroValueIsUnknownAndInert(t *testing.T) {
	var s Space
	if s != Unknown {
		t.Fatalf("zero Space = %v, want Unknown", s)
	}
	if s.Valid() {
		t.Error("Unknown.Valid() = true")
	}
	if s.ToWorking() != Identity3 || s.FromWorking() != Identity3 {
		t.Error("Unknown must have identity conversion matrices")
	}
	if s.Decode(0.5) != 0.5 || s.Encode(0.5) != 0.5 {
		t.Error("Unknown must have an identity transfer function")
	}
	if w := s.LumaWeights(); w != [3]float64{} {
		t.Errorf("Unknown luma weights = %v, want all zero: a caller with no colour space has no luminance formula", w)
	}
}

// TestOutOfRangeSpaceDoesNotPanic: a Space read from a stale config file or a
// corrupt struct must degrade, not index out of range.
func TestOutOfRangeSpaceDoesNotPanic(t *testing.T) {
	s := Space(200)
	if s.Valid() {
		t.Error("Space(200).Valid() = true")
	}
	if s.String() != "unknown" {
		t.Errorf("Space(200).String() = %q, want %q", s.String(), "unknown")
	}
	_ = s.Primaries()
	_ = s.LumaWeights()
	_, _, _ = s.DecodeToWorking(1, 1, 1)
}

func TestParseSpaceAcceptsCommonSpellings(t *testing.T) {
	for _, c := range []struct {
		in   string
		want Space
	}{
		{"srgb", SRGB}, {"sRGB", SRGB}, {"BT.709", SRGB}, {"rec709", SRGB}, {"709", SRGB},
		{"display-p3", DisplayP3}, {"Display P3", DisplayP3}, {"displayP3", DisplayP3},
		{"p3", DisplayP3}, {"P3-D65", DisplayP3},
		{"adobe-rgb", AdobeRGB}, {"Adobe RGB (1998)", AdobeRGB}, {"AdobeRGB1998", AdobeRGB},
		{"a98", AdobeRGB}, {"opRGB", AdobeRGB},
		{"bt2020", BT2020}, {"BT.2020", BT2020}, {"Rec2020", BT2020}, {"bt2020-ncl", BT2020},
		{"linear", LinearSRGB}, {"linear-srgb", LinearSRGB}, {"scene linear", LinearSRGB},
		{"", Unknown}, {"unknown", Unknown}, {"  UNKNOWN  ", Unknown},
	} {
		got, err := ParseSpace(c.in)
		if err != nil {
			t.Errorf("ParseSpace(%q): %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("ParseSpace(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestParseSpaceRejectsNonsense(t *testing.T) {
	for _, in := range []string{"prophoto", "cmyk", "sgrb", "p4", "bt2100"} {
		got, err := ParseSpace(in)
		if err == nil {
			t.Errorf("ParseSpace(%q) = %v, want an error", in, got)
		}
		if !errors.Is(err, ErrUnknownSpace) {
			t.Errorf("ParseSpace(%q) error %v does not wrap ErrUnknownSpace", in, err)
		}
		if got != Unknown {
			t.Errorf("ParseSpace(%q) returned %v alongside its error, want Unknown", in, got)
		}
	}
}

// TestSpaceRoundTripsThroughText covers the path an Options field will take: the
// canonical String() form must parse back to the same value, and survive JSON.
func TestSpaceRoundTripsThroughText(t *testing.T) {
	for _, s := range append(Spaces(), Unknown) {
		back, err := ParseSpace(s.String())
		if err != nil || back != s {
			t.Errorf("ParseSpace(%q) = %v, %v; want %v", s.String(), back, err, s)
		}
		b, err := json.Marshal(struct{ S Space }{s})
		if err != nil {
			t.Fatalf("json.Marshal(%v): %v", s, err)
		}
		var out struct{ S Space }
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("json.Unmarshal(%s): %v", b, err)
		}
		if out.S != s {
			t.Errorf("JSON round trip of %v gave %v (via %s)", s, out.S, b)
		}
	}
}

func TestSpacesEnumeratesEverythingButUnknown(t *testing.T) {
	list := Spaces()
	if len(list) == 0 {
		t.Fatal("Spaces() is empty")
	}
	seen := map[Space]bool{}
	for _, s := range list {
		if s == Unknown {
			t.Error("Spaces() included Unknown")
		}
		if !s.Valid() {
			t.Errorf("Spaces() included the invalid %v", s)
		}
		if seen[s] {
			t.Errorf("Spaces() repeated %v", s)
		}
		seen[s] = true
		if s.String() == "" || s.Label() == "" {
			t.Errorf("%v has an empty name or label", s)
		}
	}
	for _, want := range []Space{SRGB, LinearSRGB, DisplayP3, AdobeRGB, BT2020} {
		if !seen[want] {
			t.Errorf("Spaces() omitted %v", want)
		}
	}
}

// TestDisplayP3UsesTheSRGBTransferFunction pins the single most commonly botched
// fact about Display P3: it is DCI's primaries with sRGB's curve, not DCI's
// gamma 2.6.
func TestDisplayP3UsesTheSRGBTransferFunction(t *testing.T) {
	for _, v := range []float32{0.001, 0.05, 0.25, 0.5, 0.75, 1} {
		if got, want := DisplayP3.Decode(v), SRGBDecode(v); got != want {
			t.Errorf("DisplayP3.Decode(%v) = %v, want the sRGB EOTF's %v", v, got, want)
		}
	}
	if DisplayP3.Primaries() == SRGB.Primaries() {
		t.Error("Display P3 must not share sRGB's primaries")
	}
}

// TestAdobeRGBUsesAPurePowerLaw pins the other half: Adobe RGB has no linear toe,
// so its EOTF must differ from sRGB's near black by a lot.
func TestAdobeRGBUsesAPurePowerLaw(t *testing.T) {
	if got := AdobeRGB.Decode(0.001); float64(got) >= float64(SRGBDecode(0.001))/2 {
		t.Errorf("AdobeRGB.Decode(0.001) = %v; a pure power law must be far below the sRGB toe's %v",
			got, SRGBDecode(0.001))
	}
	// A pure power law satisfies Decode(a*b) == Decode(a)*Decode(b).
	const a, b = 0.5, 0.25
	lhs := float64(AdobeRGB.Decode(a * b))
	rhs := float64(AdobeRGB.Decode(a)) * float64(AdobeRGB.Decode(b))
	if d := lhs - rhs; d > 1e-6 || d < -1e-6 {
		t.Errorf("AdobeRGB EOTF is not multiplicative: %v vs %v", lhs, rhs)
	}
	if AdobeRGB.Primaries().R != SRGB.Primaries().R {
		t.Error("Adobe RGB shares sRGB's red primary; the table is wrong")
	}
	if AdobeRGB.Primaries().G == SRGB.Primaries().G {
		t.Error("Adobe RGB must not share sRGB's green primary")
	}
}

func TestLinearMatrixIsConsistentWithToWorking(t *testing.T) {
	for _, s := range Spaces() {
		if d := LinearMatrix(s, WorkingSpace).MaxAbsDiff(s.ToWorking()); d > 1e-12 {
			t.Errorf("LinearMatrix(%v, working) disagrees with %v.ToWorking() by %g", s, s, d)
		}
		if d := LinearMatrix(WorkingSpace, s).MaxAbsDiff(s.FromWorking()); d > 1e-12 {
			t.Errorf("LinearMatrix(working, %v) disagrees with %v.FromWorking() by %g", s, s, d)
		}
		if LinearMatrix(s, s) != Identity3 {
			t.Errorf("LinearMatrix(%v, %v) is not the identity", s, s)
		}
	}
	// Composing two hops must equal the direct one.
	direct := LinearMatrix(DisplayP3, BT2020)
	via := LinearMatrix(WorkingSpace, BT2020).Mul(LinearMatrix(DisplayP3, WorkingSpace))
	if d := direct.MaxAbsDiff(via); d > 1e-12 {
		t.Errorf("P3->2020 direct and via-working disagree by %g", d)
	}
	// Unknown is inert on either side.
	if LinearMatrix(Unknown, BT2020) != Identity3 || LinearMatrix(BT2020, Unknown) != Identity3 {
		t.Error("LinearMatrix involving Unknown must be the identity")
	}
}
