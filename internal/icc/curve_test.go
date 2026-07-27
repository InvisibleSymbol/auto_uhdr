package icc

import (
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"github.com/invis/arw2uhdr/internal/color"
)

// curvTag assembles a 'curv' tag body from raw uint16 entries.
func curvTag(entries ...uint16) []byte {
	b := make([]byte, 12, 12+len(entries)*2)
	copy(b[0:4], "curv")
	binary.BigEndian.PutUint32(b[8:12], uint32(len(entries)))
	for _, e := range entries {
		b = binary.BigEndian.AppendUint16(b, e)
	}
	return b
}

// paraTag assembles a 'para' tag body from a function type and its parameters, in
// the g, a, b, c, d, e, f order the specification defines.
func paraTag(typ uint16, params ...float64) []byte {
	b := make([]byte, 12, 12+len(params)*4)
	copy(b[0:4], "para")
	binary.BigEndian.PutUint16(b[8:10], typ)
	for _, p := range params {
		b = binary.BigEndian.AppendUint32(b, toS15Fixed16(p))
	}
	return b
}

func TestCurvEncodingsAreDistinguished(t *testing.T) {
	for _, c := range []struct {
		name string
		body []byte
		kind CurveKind
		// probe is a point to check, with the value the encoding demands there.
		x, want float64
		tol     float64
	}{
		{
			// Zero entries is the specification's spelling of "identity". Read as
			// an empty table it would come out as a constant instead.
			name: "zero entries is the identity",
			body: curvTag(), kind: CurveIdentity, x: 0.25, want: 0.25, tol: 0,
		},
		{
			// One entry is a u8Fixed8 gamma, not a sample. 0x0233 is 563/256 =
			// 2.19921875, the Adobe RGB exponent, and the single most common way
			// this field is misread.
			name: "one entry is a u8Fixed8 gamma",
			body: curvTag(0x0233), kind: CurveGamma, x: 0.5, want: math.Pow(0.5, 563.0/256), tol: 1e-12,
		},
		{
			name: "two entries is a table",
			body: curvTag(0, 65535), kind: CurveTable, x: 0.25, want: 0.25, tol: 1e-9,
		},
		{
			name: "many entries is a table",
			body: curvTag(0, 16384, 49151, 65535), kind: CurveTable, x: 1.0 / 3, want: 16384.0 / 65535, tol: 1e-9,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			cur, err := parseCurve(c.body)
			if err != nil {
				t.Fatalf("parseCurve: %v", err)
			}
			if cur.Kind != c.kind {
				t.Fatalf("kind = %v, want %v", cur.Kind, c.kind)
			}
			if got := cur.Eval(c.x); math.Abs(got-c.want) > c.tol {
				t.Errorf("Eval(%v) = %v, want %v", c.x, got, c.want)
			}
			if cur.Describe() == "" {
				t.Error("Describe() is empty")
			}
		})
	}
}

func TestGammaCurveIsReadAsU8Fixed8(t *testing.T) {
	// 0x0100 is 1.0, 0x0180 is 1.5, 0x0233 is 563/256. Reading the field as a
	// plain integer would give 256, 384 and 563.
	for _, c := range []struct {
		raw  uint16
		want float64
	}{{0x0100, 1}, {0x0180, 1.5}, {0x0233, 563.0 / 256}, {0x0233, 2.19921875}} {
		cur, err := parseCurve(curvTag(c.raw))
		if err != nil {
			t.Fatalf("0x%04x: %v", c.raw, err)
		}
		if cur.Gamma != c.want {
			t.Errorf("0x%04x parsed as gamma %v, want %v", c.raw, cur.Gamma, c.want)
		}
	}
}

// TestParaType3IsTheSRGBCurve is the case that actually appears in the wild: every
// v4 sRGB profile, including the littleCMS one checked in here, encodes its EOTF as
// parametric type 3. If the parameter order or the branch point were wrong, a real
// sRGB profile would fail to identify as sRGB.
func TestParaType3IsTheSRGBCurve(t *testing.T) {
	// g, a, b, c, d for sRGB.
	cur, err := parseCurve(paraTag(3, 2.4, 1/1.055, 0.055/1.055, 1/12.92, 0.04045))
	if err != nil {
		t.Fatalf("parseCurve: %v", err)
	}
	if cur.Kind != CurveParametric || cur.ParamType != 3 {
		t.Fatalf("kind/type = %v/%d, want parametric/3", cur.Kind, cur.ParamType)
	}
	var worst, at float64
	for i := 0; i <= 2000; i++ {
		x := float64(i) / 2000
		want := float64(color.SRGBDecode(float32(x)))
		if d := math.Abs(cur.Eval(x) - want); d > worst {
			worst, at = d, x
		}
	}
	// The parameters go through s15Fixed16, so ~1.5e-5 of quantisation on each is
	// unavoidable; the tolerance is that, not the curve shape.
	if worst > 5e-5 {
		t.Errorf("parametric sRGB differs from color.SRGBDecode by %g at x=%g", worst, at)
	}
	t.Logf("para type 3 vs color.SRGBDecode: worst %.3g at x=%.4f", worst, at)

	// The linear toe must be a real branch, not a rounding artefact: below d the
	// curve is c*x, which at x=0.02 is a long way from the power branch.
	if got, want := cur.Eval(0.02), 0.02/12.92; math.Abs(got-want) > 1e-5 {
		t.Errorf("below the knee Eval(0.02) = %v, want the linear branch's %v", got, want)
	}
}

// TestEveryParaTypeEvaluates walks all five function types from ICC.1 table 65,
// checking each against its formula written out independently.
//
// The reference formulas read the *parsed* parameters rather than the nominal ones.
// That is deliberate: s15Fixed16 shifts the branch point d by up to 1.5e-5, and
// types 3 and 4 are discontinuous there, so comparing against the nominal d would
// measure the size of the discontinuity instead of the correctness of the code.
func TestEveryParaTypeEvaluates(t *testing.T) {
	const g, a, b, c, d, e, f = 2.4, 0.9, 0.05, 0.08, 0.3, 0.02, 0.01
	for _, tc := range []struct {
		typ    uint16
		params []float64
		want   func(p []float64, x float64) float64
	}{
		{0, []float64{g}, func(p []float64, x float64) float64 {
			return math.Pow(x, p[0])
		}},
		{1, []float64{g, a, b}, func(p []float64, x float64) float64 {
			if x >= -p[2]/p[1] {
				return math.Pow(p[1]*x+p[2], p[0])
			}
			return 0
		}},
		{2, []float64{g, a, b, c}, func(p []float64, x float64) float64 {
			if x >= -p[2]/p[1] {
				return math.Pow(p[1]*x+p[2], p[0]) + p[3]
			}
			return p[3]
		}},
		{3, []float64{g, a, b, c, d}, func(p []float64, x float64) float64 {
			if x >= p[4] {
				return math.Pow(p[1]*x+p[2], p[0])
			}
			return p[3] * x
		}},
		{4, []float64{g, a, b, c, d, e, f}, func(p []float64, x float64) float64 {
			if x >= p[4] {
				return math.Pow(p[1]*x+p[2], p[0]) + p[5]
			}
			return p[3]*x + p[6]
		}},
	} {
		cur, err := parseCurve(paraTag(tc.typ, tc.params...))
		if err != nil {
			t.Fatalf("type %d: %v", tc.typ, err)
		}
		if len(cur.Params) != len(tc.params) {
			t.Fatalf("type %d: parsed %d params, want %d", tc.typ, len(cur.Params), len(tc.params))
		}
		for i, want := range tc.params {
			if math.Abs(cur.Params[i]-want) > 2e-5 {
				t.Errorf("type %d: param %d parsed as %v, want %v", tc.typ, i, cur.Params[i], want)
			}
		}
		var worst, at float64
		for i := 0; i <= 2000; i++ {
			x := float64(i) / 2000
			if diff := math.Abs(cur.Eval(x) - tc.want(cur.Params, x)); diff > worst {
				worst, at = diff, x
			}
		}
		if worst > 1e-12 {
			t.Errorf("type %d: deviates from its formula by %g at x=%g", tc.typ, worst, at)
		}
		if cur.Describe() == "" {
			t.Errorf("type %d: Describe() is empty", tc.typ)
		}
	}
	// Types 3 and 4 have a linear segment below d, so the two branches must both
	// be reachable on [0,1] for the walk above to have exercised them.
	cur, err := parseCurve(paraTag(3, g, a, b, c, d))
	if err != nil {
		t.Fatal(err)
	}
	if lo, hi := cur.Eval(d/2), cur.Eval((d+1)/2); math.Abs(lo-c*d/2) > 1e-5 || hi <= lo {
		t.Errorf("type 3 branches look wrong: below-knee %v, above-knee %v", lo, hi)
	}
}

// TestCurveEvalOutsideUnitRange documents the extended-range policy: out-of-range
// inputs extend the curve rather than clamping, so ordering is preserved. A gain map
// pipeline routinely sees values above 1, and a curve that flattened there would
// silently destroy highlight detail.
func TestCurveEvalOutsideUnitRange(t *testing.T) {
	table, err := parseCurve(curvTag(0, 16384, 49151, 65535))
	if err != nil {
		t.Fatal(err)
	}
	if v := table.Eval(1.5); v <= 1 {
		t.Errorf("table Eval(1.5) = %v; extrapolation must exceed the top entry, not clamp", v)
	}
	if v := table.Eval(-0.5); v >= 0 {
		t.Errorf("table Eval(-0.5) = %v; extrapolation must go below zero, not clamp", v)
	}
	// Strict monotonicity across the whole extended range.
	prev := math.Inf(-1)
	for i := -50; i <= 150; i++ {
		x := float64(i) / 100
		v := table.Eval(x)
		if v <= prev {
			t.Fatalf("table is not increasing: Eval(%v) = %v after %v", x, v, prev)
		}
		prev = v
	}

	// A power law extends oddly, so negatives keep their sign rather than becoming
	// NaN — which is what math.Pow of a negative base returns.
	gamma, err := parseCurve(curvTag(0x0233))
	if err != nil {
		t.Fatal(err)
	}
	if v := gamma.Eval(-0.5); v >= 0 || math.IsNaN(v) {
		t.Errorf("gamma Eval(-0.5) = %v, want a finite negative value", v)
	}
	if v, w := gamma.Eval(-0.5), -gamma.Eval(0.5); math.Abs(v-w) > 1e-12 {
		t.Errorf("gamma extension is not odd: %v vs %v", v, w)
	}
}

// TestDegenerateTablesDoNotDivideByZero covers the shapes a hostile or careless
// writer can produce and that the interpolation arithmetic would otherwise trip on.
func TestDegenerateTablesDoNotDivideByZero(t *testing.T) {
	for _, c := range []struct {
		name string
		cur  Curve
		x    float64
		want float64
	}{
		{"nil table", Curve{Kind: CurveTable}, 0.4, 0.4},
		{"single-entry table", Curve{Kind: CurveTable, Table: []float64{0.25}}, 0.4, 0.25},
		{"two-entry table at the top", Curve{Kind: CurveTable, Table: []float64{0, 1}}, 1, 1},
		{"zero value", Curve{}, 0.4, 0.4},
		{"unknown kind", Curve{Kind: CurveKind(99)}, 0.4, 0.4},
	} {
		got := c.cur.Eval(c.x)
		if math.Abs(got-c.want) > 1e-12 {
			t.Errorf("%s: Eval(%v) = %v, want %v", c.name, c.x, got, c.want)
		}
		if math.IsNaN(got) || math.IsInf(got, 0) {
			t.Errorf("%s: Eval(%v) = %v", c.name, c.x, got)
		}
	}
}

// TestUnderspecifiedParaCurvesFallBackToTheIdentity: Eval must not index past the
// end of Params if a Curve is assembled by hand with too few of them. Parsing can
// never produce this, but Curve is an exported struct with exported fields.
func TestUnderspecifiedParaCurvesFallBackToTheIdentity(t *testing.T) {
	for typ := range uint16(5) {
		cur := Curve{Kind: CurveParametric, ParamType: typ} // no params at all
		if got := cur.Eval(0.4); got != 0.4 {
			t.Errorf("type %d with no params: Eval(0.4) = %v, want the identity's 0.4", typ, got)
		}
	}
	// A zero 'a' in types 1 and 2 makes -b/a infinite or NaN; the result must still
	// be finite.
	for _, cur := range []Curve{
		{Kind: CurveParametric, ParamType: 1, Params: []float64{2.4, 0, 0.05}},
		{Kind: CurveParametric, ParamType: 2, Params: []float64{2.4, 0, 0.05, 0.1}},
	} {
		if v := cur.Eval(0.4); math.IsNaN(v) || math.IsInf(v, 0) {
			t.Errorf("type %d with a=0: Eval(0.4) = %v", cur.ParamType, v)
		}
	}
}

func TestMalformedCurveTagsAreRejectedNotPanicked(t *testing.T) {
	valid := curvTag(0, 16384, 49151, 65535)
	para := paraTag(3, 2.4, 1/1.055, 0.055/1.055, 1/12.92, 0.04045)

	badCount := curvTag(0, 1)
	binary.BigEndian.PutUint32(badCount[8:12], 1000) // claims 1000 entries, holds 2

	badParaCount := append([]byte(nil), para...)
	badParaCount = badParaCount[:14] // type 3 needs 5 params, this holds part of one

	unknownPara := paraTag(9, 1)

	for _, c := range []struct {
		name string
		body []byte
	}{
		{"empty", nil},
		{"signature only", []byte("curv")},
		{"seven bytes", []byte("curvxxx")},
		{"curv header truncated", valid[:10]},
		{"curv entry count lies", badCount},
		{"curv one entry, no room", curvTag(0x0233)[:13]},
		{"para header truncated", para[:10]},
		{"para params truncated", badParaCount},
		{"para unknown function type", unknownPara},
		{"unrecognised type signature", append([]byte("wxyz"), make([]byte, 16)...)},
		{"curv gamma of zero", curvTag(0)},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("parseCurve panicked: %v", r)
				}
			}()
			cur, err := parseCurve(c.body)
			if err == nil {
				t.Fatalf("parseCurve accepted it, returning %+v", cur)
			}
			if !errors.Is(err, ErrMalformed) {
				t.Errorf("error %v does not wrap ErrMalformed", err)
			}
		})
	}
}

// TestTruncationOfEveryCurvePrefixIsSafe is the brute-force half: every prefix of a
// valid tag must produce an error or a usable curve, never a panic.
func TestTruncationOfEveryCurvePrefixIsSafe(t *testing.T) {
	bodies := [][]byte{
		curvTag(),
		curvTag(0x0233),
		curvTag(0, 16384, 49151, 65535),
		paraTag(0, 2.2),
		paraTag(4, 2.4, 0.9, 0.05, 0.08, 0.3, 0.02, 0.01),
	}
	for _, body := range bodies {
		for n := range len(body) + 1 {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("parseCurve panicked on a %d-byte prefix of %q: %v", n, body[0:4], r)
					}
				}()
				if cur, err := parseCurve(body[:n]); err == nil {
					_ = cur.Eval(0.5)
					_ = cur.Describe()
				}
			}()
		}
	}
}

func TestCurveKindNames(t *testing.T) {
	for k, want := range map[CurveKind]string{
		CurveNone:       "none",
		CurveIdentity:   "identity",
		CurveGamma:      "gamma",
		CurveTable:      "table",
		CurveParametric: "parametric",
		CurveKind(200):  "none",
	} {
		if got := k.String(); got != want {
			t.Errorf("CurveKind(%d).String() = %q, want %q", k, got, want)
		}
	}
}

// TestTRCAccessorsReportMissingTags: a profile with no curves is a real thing (a LUT
// profile has none), and asking for one must be an error rather than a zero Curve
// that silently behaves as the identity.
func TestTRCAccessorsReportMissingTags(t *testing.T) {
	p, err := Parse(lcmsProfile(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.TRC("zTRC"); err == nil {
		t.Error("TRC of a nonexistent tag succeeded")
	} else if !errors.Is(err, ErrMalformed) {
		t.Errorf("error %v does not wrap ErrMalformed", err)
	}

	// The real profile's three curves must all parse and agree, since they share a
	// byte range.
	r, g, b, err := p.TRCs()
	if err != nil {
		t.Fatalf("TRCs: %v", err)
	}
	for name, c := range map[string]Curve{"gTRC": g, "bTRC": b} {
		if c.Kind != r.Kind || c.ParamType != r.ParamType {
			t.Errorf("%s (%v) differs from rTRC (%v)", name, c.Describe(), r.Describe())
		}
	}
	if r.Kind != CurveParametric {
		t.Errorf("the littleCMS v4 profile's curve parsed as %v, want parametric", r.Kind)
	}
	t.Logf("littleCMS v4 sRGB curve: %s, params %v", r.Describe(), r.Params)

	// Empty and nil profiles must not panic.
	for _, np := range []*Profile{{}, {Raw: []byte{}}} {
		if _, err := np.TRC("rTRC"); err == nil {
			t.Error("TRC on an empty profile succeeded")
		}
		if _, _, _, err := np.TRCs(); err == nil {
			t.Error("TRCs on an empty profile succeeded")
		}
	}
}
