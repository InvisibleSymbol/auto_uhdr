package color

import (
	"math"
	"testing"
)

// Published RGB-to-XYZ matrices, transcribed from independent sources. Nothing in
// the package is derived from these; they exist only so the derivation can be
// checked against somebody else's arithmetic.
var (
	// Bruce Lindbloom, "RGB/XYZ Matrices", sRGB with a D65 reference white.
	publishedSRGBToXYZ = Matrix3{
		{0.4124564, 0.3575761, 0.1804375},
		{0.2126729, 0.7151522, 0.0721750},
		{0.0193339, 0.1191920, 0.9503041},
	}
	// Bruce Lindbloom, "RGB/XYZ Matrices", Adobe RGB (1998) with a D65 reference white.
	publishedAdobeRGBToXYZ = Matrix3{
		{0.5767309, 0.1855540, 0.1881852},
		{0.2973769, 0.6273491, 0.0752741},
		{0.0270343, 0.0706872, 0.9911085},
	}
	// CSS Color Module Level 4, lin_P3_to_XYZ.
	publishedP3ToXYZ = Matrix3{
		{0.4865709486482162, 0.26566769316909306, 0.19821728523436250},
		{0.2289745640697488, 0.69173852183650620, 0.07928691409374500},
		{0.0000000000000000, 0.04511338185890264, 1.04394436890097620},
	}
	// CSS Color Module Level 4, lin_2020_to_XYZ (matching ITU-R BT.2020-2).
	publishedBT2020ToXYZ = Matrix3{
		{0.63695804830129140, 0.14461690358620832, 0.16888097516417205},
		{0.26270021201126710, 0.67799807151887080, 0.05930171646986196},
		{0.00000000000000000, 0.02807269304908743, 1.06098505771079100},
	}
	// CSS Color Module Level 4, the composition XYZ_to_lin_sRGB . lin_P3_to_XYZ.
	publishedP3ToSRGB = Matrix3{
		{1.2249401762805756, -0.2249401762805754, 0.0000000000000000},
		{-0.0420569550875720, 1.0420569550875730, 0.0000000000000000},
		{-0.0196375543940040, -0.0786360451420700, 1.0982736094847432},
	}

	// The reference white Lindbloom's tables are computed against: ASTM E308 D65,
	// XYZ (0.95047, 1, 1.08883), whose chromaticity is (0.312727, 0.329023).
	// The standards themselves (IEC 61966-2-1, ITU-R BT.709-6, Adobe RGB 1998)
	// quote D65 to four decimal places as (0.3127, 0.3290), which is what this
	// package ships. The difference between the two spellings is the entire gap
	// between the shipped matrices and the published ones — see
	// TestRGBToXYZMatchesPublishedAtThePublishersWhitePoint.
	astmD65 = chromaOf(XYZ{0.95047, 1.0, 1.08883})
)

// TestRGBToXYZMatchesPublished checks the primaries-derived matrices against the
// published ones using the white point each *standard* specifies, (0.3127, 0.3290).
//
// Tolerance: 2.5e-4 on any single element. That is not float noise, and the test
// says so on purpose — it is the systematic offset produced by the four-decimal D65
// the standards print. The companion test below pins the derivation itself to 1e-7
// by using the publisher's own white point, which is the check that would actually
// catch a wrong primary or a transposed matrix.
func TestRGBToXYZMatchesPublished(t *testing.T) {
	const tol = 2.5e-4
	for _, c := range []struct {
		space Space
		want  Matrix3
	}{
		{SRGB, publishedSRGBToXYZ},
		{LinearSRGB, publishedSRGBToXYZ},
		{DisplayP3, publishedP3ToXYZ},
		{AdobeRGB, publishedAdobeRGBToXYZ},
		{BT2020, publishedBT2020ToXYZ},
	} {
		got := c.space.RGBToXYZ()
		if d := got.MaxAbsDiff(c.want); d > tol {
			t.Errorf("%s RGBToXYZ max element error %g > %g\n got  %v\n want %v",
				c.space, d, tol, got, c.want)
		} else {
			t.Logf("%-12s RGBToXYZ max element error %.3g", c.space, d)
		}
	}
}

// TestRGBToXYZMatchesPublishedAtThePublishersWhitePoint is the strict version: feed
// the derivation the same reference white the published table used and the two must
// agree to the precision the table is printed at.
//
// Display P3 and BT.2020 are checked against CSS Color 4, which uses the standards'
// (0.3127, 0.3290), so they are held to 1e-15 — machine precision. sRGB and Adobe
// RGB are checked against Lindbloom, who uses ASTM E308 D65, and are held to 1e-7,
// the rounding of his seven-decimal tables.
func TestRGBToXYZMatchesPublishedAtThePublishersWhitePoint(t *testing.T) {
	for _, c := range []struct {
		name string
		prim Primaries
		want Matrix3
		tol  float64
	}{
		{"sRGB @ ASTM D65", withWhite(PrimariesBT709, astmD65), publishedSRGBToXYZ, 1e-7},
		{"AdobeRGB @ ASTM D65", withWhite(PrimariesAdobeRGB, astmD65), publishedAdobeRGBToXYZ, 1e-7},
		{"DisplayP3 @ D65", PrimariesP3, publishedP3ToXYZ, 1e-15},
		{"BT2020 @ D65", PrimariesBT2020, publishedBT2020ToXYZ, 1e-15},
	} {
		got := c.prim.RGBToXYZ()
		if d := got.MaxAbsDiff(c.want); d > c.tol {
			t.Errorf("%s: max element error %g > %g\n got  %v\n want %v", c.name, d, c.tol, got, c.want)
		} else {
			t.Logf("%-22s max element error %.3g (tol %g)", c.name, d, c.tol)
		}
	}
}

func withWhite(p Primaries, w Chromaticity) Primaries { p.White = w; return p }

// TestToWorkingMatchesPublishedCrossMatrix checks the composed space-to-working
// matrix, not just its two halves, against an independently published composition.
func TestToWorkingMatchesPublishedCrossMatrix(t *testing.T) {
	const tol = 1e-7
	got := DisplayP3.ToWorking()
	if d := got.MaxAbsDiff(publishedP3ToSRGB); d > tol {
		t.Errorf("DisplayP3 -> linear sRGB max element error %g > %g\n got  %v\n want %v",
			d, tol, got, publishedP3ToSRGB)
	} else {
		t.Logf("DisplayP3 -> linear sRGB max element error %.3g", d)
	}
}

// TestLumaWeightsMatchPublished pins the coefficients callers currently hardcode.
// BT.709's are the famous 0.2126/0.7152/0.0722; every other space has its own, and
// the point of the package is that they come out of the same primaries the matrices
// do.
func TestLumaWeightsMatchPublished(t *testing.T) {
	const tol = 5e-5 // dominated by the four-decimal D65, as above
	for _, c := range []struct {
		space Space
		want  [3]float64
	}{
		{SRGB, [3]float64{0.2126, 0.7152, 0.0722}},               // ITU-R BT.709-6
		{LinearSRGB, [3]float64{0.2126, 0.7152, 0.0722}},         // same primaries
		{BT2020, [3]float64{0.2627, 0.6780, 0.0593}},             // ITU-R BT.2020-2
		{DisplayP3, [3]float64{0.2289746, 0.6917385, 0.0792869}}, // CSS Color 4, Y row
		{AdobeRGB, [3]float64{0.2973769, 0.6273491, 0.0752741}},  // Lindbloom, Y row
	} {
		got := c.space.LumaWeights()
		for i := range 3 {
			if d := math.Abs(got[i] - c.want[i]); d > tol {
				t.Errorf("%s luma weight %d = %.7f, want %.7f (err %g > %g)",
					c.space, i, got[i], c.want[i], d, tol)
			}
		}
		t.Logf("%-12s luma weights %.7f", c.space, got)
	}
}

// TestLumaWeightsDifferBetweenSpaces is the finding this package exists for: using
// BT.709's weights on Adobe RGB or Display P3 pixels is not a rounding error, it is
// a several-percent error in the green channel, and because it is per-channel it
// shows up as a hue shift.
func TestLumaWeightsDifferBetweenSpaces(t *testing.T) {
	base := SRGB.LumaWeights()
	for _, s := range []Space{DisplayP3, AdobeRGB, BT2020} {
		w := s.LumaWeights()
		var worst float64
		for i := range 3 {
			worst = math.Max(worst, math.Abs(w[i]-base[i]))
		}
		if worst < 0.005 {
			t.Errorf("%s luma weights are within %g of BT.709's; the table is probably wrong", s, worst)
		}
		t.Logf("%-12s largest luma-weight difference from BT.709: %.4f", s, worst)
	}
}

// TestLumaWeightsSumToOne: a luminance formula that does not send white to Y=1 is
// not a luminance formula.
func TestLumaWeightsSumToOne(t *testing.T) {
	for _, s := range Spaces() {
		w := s.LumaWeights()
		if d := math.Abs(w[0] + w[1] + w[2] - 1); d > 1e-12 {
			t.Errorf("%s luma weights sum to %.15f, want 1", s, w[0]+w[1]+w[2])
		}
		if y := s.Luma(1, 1, 1); math.Abs(y-1) > 1e-12 {
			t.Errorf("%s Luma(1,1,1) = %v, want 1", s, y)
		}
	}
}

// TestRGBToXYZSendsWhiteToWhite is the defining property of the construction: the
// scale factors exist precisely so that (1,1,1) is the white point.
func TestRGBToXYZSendsWhiteToWhite(t *testing.T) {
	for _, s := range Spaces() {
		p := s.Primaries()
		want := p.WhiteXYZ()
		x, y, z := s.RGBToXYZ().Apply(1, 1, 1)
		for _, c := range []struct {
			name     string
			got, exp float64
		}{{"X", x, want.X}, {"Y", y, want.Y}, {"Z", z, want.Z}} {
			if math.Abs(c.got-c.exp) > 1e-12 {
				t.Errorf("%s: RGB(1,1,1) -> %s = %.15f, want %.15f", s, c.name, c.got, c.exp)
			}
		}
	}
}

// TestToWorkingPreservesNeutrals: every cross-space matrix must map white to white
// exactly, or grey ramps acquire a tint. Equivalently, every row sums to 1.
func TestToWorkingPreservesNeutrals(t *testing.T) {
	for _, s := range Spaces() {
		m := s.ToWorking()
		for i := range 3 {
			if d := math.Abs(m[i][0] + m[i][1] + m[i][2] - 1); d > 1e-12 {
				t.Errorf("%s ToWorking row %d sums to %.15f, want 1 (%v)", s, i, m[i][0]+m[i][1]+m[i][2], m)
			}
		}
		r, g, b := m.Apply(0.5, 0.5, 0.5)
		if math.Abs(r-0.5) > 1e-12 || math.Abs(g-0.5) > 1e-12 || math.Abs(b-0.5) > 1e-12 {
			t.Errorf("%s ToWorking tinted mid-grey: (%v,%v,%v)", s, r, g, b)
		}
	}
}

// TestToWorkingRoundTrips: ToWorking and FromWorking must be inverses.
func TestToWorkingRoundTrips(t *testing.T) {
	for _, s := range Spaces() {
		got := s.FromWorking().Mul(s.ToWorking())
		if d := got.MaxAbsDiff(Identity3); d > 1e-12 {
			t.Errorf("%s FromWorking*ToWorking is not the identity (max err %g): %v", s, d, got)
		}
	}
}

// TestWorkingSpaceMatricesAreExactlyIdentity: sRGB, linear sRGB and the working
// space share primaries, so their conversion must be bit-exactly the identity. A
// matrix full of 1e-16 residues would still be "correct" but would cost a matrix
// multiply per pixel on the overwhelmingly common path and perturb values that
// should be untouched.
func TestWorkingSpaceMatricesAreExactlyIdentity(t *testing.T) {
	for _, s := range []Space{SRGB, LinearSRGB, WorkingSpace} {
		if s.ToWorking() != Identity3 {
			t.Errorf("%s ToWorking is not exactly the identity: %v", s, s.ToWorking())
		}
		if s.FromWorking() != Identity3 {
			t.Errorf("%s FromWorking is not exactly the identity: %v", s, s.FromWorking())
		}
	}
}

// TestWideGamutColoursLeaveTheBT709Gamut: a saturated primary of a wider space sits
// outside sRGB, so it must convert to a working-space triple with a channel above 1
// and at least one below 0. If the matrix silently clamped, or were the identity,
// this would not happen and the wide-gamut source would merely look desaturated.
//
// Which primary is out of gamut differs by space, and that is itself worth pinning:
// Adobe RGB's red and blue primaries are *identical* to BT.709's, so only its green
// leaves the gamut. That is exactly why treating Adobe RGB as sRGB skews the channel
// that carries most of the luminance.
func TestWideGamutColoursLeaveTheBT709Gamut(t *testing.T) {
	for _, c := range []struct {
		space   Space
		primary string
		rgb     [3]float64
	}{
		{DisplayP3, "red", [3]float64{1, 0, 0}},
		{DisplayP3, "green", [3]float64{0, 1, 0}},
		{AdobeRGB, "green", [3]float64{0, 1, 0}},
		{BT2020, "red", [3]float64{1, 0, 0}},
		{BT2020, "green", [3]float64{0, 1, 0}},
		{BT2020, "blue", [3]float64{0, 0, 1}},
	} {
		r, g, b := c.space.ToWorking().Apply(c.rgb[0], c.rgb[1], c.rgb[2])
		// A primary outside the BT.709 triangle necessarily needs a negative
		// channel to be reproduced on BT.709 primaries. That negative is the
		// evidence the matrix is genuinely widening rather than clamping.
		var below bool
		for _, v := range [3]float64{r, g, b} {
			below = below || v < -1e-6
		}
		if !below {
			t.Errorf("%s %s -> working (% .4f, % .4f, % .4f) has no negative channel, so it is inside BT.709; the matrix is not widening",
				c.space, c.primary, r, g, b)
		}
		t.Logf("%-11s %-5s -> working sRGB (% .4f, % .4f, % .4f)", c.space, c.primary, r, g, b)
	}
	// The converse, and the reason the green case above is the interesting one:
	// Adobe RGB's red and blue primaries are BT.709's, so they stay on-axis.
	for _, c := range []struct {
		name string
		rgb  [3]float64
	}{{"red", [3]float64{1, 0, 0}}, {"blue", [3]float64{0, 0, 1}}} {
		r, g, b := AdobeRGB.ToWorking().Apply(c.rgb[0], c.rgb[1], c.rgb[2])
		out := [3]float64{r, g, b}
		for i, v := range out {
			if c.rgb[i] == 0 && math.Abs(v) > 1e-9 {
				t.Errorf("Adobe RGB %s leaked %g into channel %d; its %s primary equals BT.709's",
					c.name, v, i, c.name)
			}
		}
		t.Logf("adobe-rgb   %-5s -> working sRGB (% .4f, % .4f, % .4f)", c.name, r, g, b)
	}
}

func TestMatrixInverseAndMul(t *testing.T) {
	m := Matrix3{{2, 0, 1}, {1, 3, 2}, {1, 1, 4}}
	inv, ok := m.Inverse()
	if !ok {
		t.Fatal("Inverse reported a singular matrix for a non-singular one")
	}
	if d := m.Mul(inv).MaxAbsDiff(Identity3); d > 1e-12 {
		t.Errorf("m*inv is not the identity (err %g): %v", d, m.Mul(inv))
	}
	if d := inv.Mul(m).MaxAbsDiff(Identity3); d > 1e-12 {
		t.Errorf("inv*m is not the identity (err %g): %v", d, inv.Mul(m))
	}
	if got := m.Det(); math.Abs(got-18) > 1e-12 {
		t.Errorf("Det = %v, want 18", got)
	}
	// Mul must not be commutative-by-accident: a wrong index in the inner loop
	// often still passes symmetric tests.
	n := Matrix3{{0, 1, 0}, {0, 0, 1}, {1, 0, 0}}
	if m.Mul(n) == n.Mul(m) {
		t.Error("Mul appears to ignore operand order")
	}
	// Apply must agree with Mul on a basis vector (column extraction).
	r, g, b := m.Apply(0, 1, 0)
	if r != m[0][1] || g != m[1][1] || b != m[2][1] {
		t.Errorf("Apply(0,1,0) = (%v,%v,%v), want column 1 (%v,%v,%v)", r, g, b, m[0][1], m[1][1], m[2][1])
	}
}

// TestSingularInverseDegradesToIdentity: an inverse that returned NaNs would poison
// every downstream pixel silently. Returning the identity plus ok=false keeps a
// caller that ignores the flag at "did nothing" rather than "destroyed the image".
func TestSingularInverseDegradesToIdentity(t *testing.T) {
	sing := Matrix3{{1, 2, 3}, {2, 4, 6}, {1, 1, 1}} // row 1 == 2 * row 0
	inv, ok := sing.Inverse()
	if ok {
		t.Error("Inverse reported success on a singular matrix")
	}
	if inv != Identity3 {
		t.Errorf("singular Inverse = %v, want the identity", inv)
	}
}

// TestDegeneratePrimariesDoNotProduceNaN: collinear primaries cannot span a gamut.
// The derivation must fall back rather than emit NaNs that only surface as black
// pixels three stages later.
func TestDegeneratePrimariesDoNotProduceNaN(t *testing.T) {
	bad := Primaries{
		R:     Chromaticity{0.3, 0.3},
		G:     Chromaticity{0.3, 0.3},
		B:     Chromaticity{0.3, 0.3},
		White: D65,
	}
	m := bad.RGBToXYZ()
	for i := range 3 {
		for j := range 3 {
			if math.IsNaN(m[i][j]) || math.IsInf(m[i][j], 0) {
				t.Fatalf("degenerate primaries produced %v at [%d][%d]: %v", m[i][j], i, j, m)
			}
		}
	}
}

// TestBradfordAdaptationIsInvertibleAndNeutral covers the piece the ICC parser
// leans on: adapting D65 to D50 and back must be the identity, and adapting a white
// point to itself must not move anything.
func TestBradfordAdaptationIsInvertibleAndNeutral(t *testing.T) {
	d65 := D65.XYZ()
	fwd := Adapt(d65, D50)
	back := Adapt(D50, d65)
	if d := back.Mul(fwd).MaxAbsDiff(Identity3); d > 1e-12 {
		t.Errorf("D65->D50->D65 is not the identity (err %g)", d)
	}
	// D65 white must land exactly on D50 white.
	x, y, z := fwd.Apply(d65.X, d65.Y, d65.Z)
	if math.Abs(x-D50.X) > 1e-12 || math.Abs(y-D50.Y) > 1e-12 || math.Abs(z-D50.Z) > 1e-12 {
		t.Errorf("Adapt(D65,D50) sent white to (%v,%v,%v), want (%v,%v,%v)", x, y, z, D50.X, D50.Y, D50.Z)
	}
	if d := Adapt(d65, d65).MaxAbsDiff(Identity3); d > 1e-12 {
		t.Errorf("adapting a white point to itself is not the identity (err %g)", d)
	}
}

// TestPrimariesRoundTripThroughD50Colorants is the ICC path in miniature: build the
// D50-adapted colorants a profile would store, then recover the chromaticities from
// them. The recovered primaries must be the ones we started with.
func TestPrimariesRoundTripThroughD50Colorants(t *testing.T) {
	for _, s := range Spaces() {
		p := s.Primaries()
		m := p.ToXYZD50()
		r := XYZ{m[0][0], m[1][0], m[2][0]}
		g := XYZ{m[0][1], m[1][1], m[2][1]}
		b := XYZ{m[0][2], m[1][2], m[2][2]}
		got := PrimariesFromColorants(r, g, b, p.WhiteXYZ())
		if d := p.MaxChromaDelta(got); d > 1e-12 {
			t.Errorf("%s: primaries did not survive the D50 colorant round trip, max xy delta %g\n got  %+v\n want %+v",
				s, d, got, p)
		}
	}
}

// TestMaxChromaDeltaSeparatesTheKnownSpaces: the nearest-space matcher thresholds on
// this number, so the real spaces must be far further apart than the threshold.
func TestMaxChromaDeltaSeparatesTheKnownSpaces(t *testing.T) {
	list := []Space{SRGB, DisplayP3, AdobeRGB, BT2020}
	for i, a := range list {
		for _, b := range list[i+1:] {
			d := a.Primaries().MaxChromaDelta(b.Primaries())
			if d < 0.01 {
				t.Errorf("%s and %s are only %g apart in xy; they cannot be told apart by primaries", a, b, d)
			}
			t.Logf("%-10s vs %-10s max xy delta %.4f", a, b, d)
		}
	}
	if d := SRGB.Primaries().MaxChromaDelta(LinearSRGB.Primaries()); d != 0 {
		t.Errorf("sRGB and linear sRGB must have identical primaries, got delta %g", d)
	}
}
