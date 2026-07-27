package icc

import (
	"encoding/binary"
	"errors"
	"math"
	"os"
	"testing"

	"github.com/invis/arw2uhdr/internal/color"
)

// lcmsProfile is a real ICC v4 profile emitted by littleCMS 2.18. It is checked in
// as external test data on purpose: a parser tested only against its own writer's
// output proves nothing about the layouts other people produce. This one exercises
// three things this package's own writer never emits — the v4 'mluc' description,
// the v4 'para' parametric curve, and a tag directory in which rTRC, gTRC and bTRC
// all point at one shared byte range.
func lcmsProfile(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/lcms_srgb_v4.icc")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func builtProfile(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/built_srgb_v2.icc")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseRealLittleCMSProfile(t *testing.T) {
	p, err := Parse(lcmsProfile(t))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got, want := p.Header.Version.String(), "4.4.0"; got != want {
		t.Errorf("version = %s, want %s", got, want)
	}
	if p.Header.Class != "mntr" || p.Header.DataSpace != "RGB " || p.Header.PCS != "XYZ " {
		t.Errorf("header class/space/pcs = %q/%q/%q, want mntr/\"RGB \"/\"XYZ \"",
			p.Header.Class, p.Header.DataSpace, p.Header.PCS)
	}
	if !p.Header.IsRGBMatrix() {
		t.Error("IsRGBMatrix() = false for an RGB/XYZ display profile")
	}
	if p.Header.CMMType != "lcms" {
		t.Errorf("CMM type = %q, want %q", p.Header.CMMType, "lcms")
	}
	// The v4 'mluc' description must decode from UTF-16BE.
	if got, want := p.Description(), "sRGB built-in"; got != want {
		t.Errorf("Description() = %q, want %q", got, want)
	}
	if got, want := p.Copyright(), "No copyright, use freely"; got != want {
		t.Errorf("Copyright() = %q, want %q", got, want)
	}
	for _, sig := range []string{"desc", "cprt", "wtpt", "chad", "rXYZ", "gXYZ", "bXYZ", "rTRC", "gTRC", "bTRC"} {
		if !p.HasTag(sig) {
			t.Errorf("tag %q missing; got %v", sig, p.TagSigs())
		}
	}
	// wtpt is D50 as the PCS requires, not the D65 the space actually uses.
	wp, ok := p.WhitePoint()
	if !ok {
		t.Fatal("no white point")
	}
	if math.Abs(wp.X-color.D50.X) > 1e-4 || math.Abs(wp.Z-color.D50.Z) > 1e-4 {
		t.Errorf("white point = %+v, want D50 %+v", wp, color.D50)
	}
}

// The three TRC tags of a real profile routinely share one byte range. A parser
// that assumed tags are disjoint would either mis-read or reject this.
func TestSharedTRCTagOffsetsAreHandled(t *testing.T) {
	p, err := Parse(lcmsProfile(t))
	if err != nil {
		t.Fatal(err)
	}
	var r, g, b Tag
	for _, tag := range p.Tags {
		switch tag.Sig {
		case "rTRC":
			r = tag
		case "gTRC":
			g = tag
		case "bTRC":
			b = tag
		}
	}
	if r.Offset != g.Offset || r.Offset != b.Offset {
		t.Skipf("this fixture does not share TRC offsets (%d/%d/%d); the shared case is untested",
			r.Offset, g.Offset, b.Offset)
	}
	rc, gc, bc, err := p.TRCs()
	if err != nil {
		t.Fatalf("TRCs: %v", err)
	}
	if rc.Kind != CurveParametric || rc.ParamType != 3 {
		t.Errorf("curve = %s, want the sRGB parametric type 3", rc.Describe())
	}
	for x := 0.0; x <= 1; x += 0.125 {
		if rc.Eval(x) != gc.Eval(x) || rc.Eval(x) != bc.Eval(x) {
			t.Errorf("shared curves disagree at %v", x)
		}
	}
}

// The whole point of parsing a profile is to get back the primaries it describes.
// littleCMS's sRGB profile must come back as sRGB's published chromaticities after
// the D50 adaptation is undone.
func TestPrimariesRecoveredFromRealProfile(t *testing.T) {
	p, err := Parse(lcmsProfile(t))
	if err != nil {
		t.Fatal(err)
	}
	prim, ok := p.Primaries()
	if !ok {
		t.Fatal("Primaries() failed")
	}
	// s15Fixed16 quantises each colorant to about 1.5e-5, and undoing Bradford
	// amplifies that a little; 1e-3 in xy is two orders of magnitude tighter than
	// the gap to the nearest other space (0.0585, P3 to Adobe RGB).
	if d := prim.MaxChromaDelta(color.SRGB.Primaries()); d > 1e-3 {
		t.Errorf("recovered primaries are %g from sRGB's: %+v", d, prim)
	} else {
		t.Logf("littleCMS sRGB profile: recovered primaries are %.6f from sRGB's published chromaticities", d)
	}
	// Without undoing 'chad' the white would land on D50, which is the mistake
	// this is guarding against; check it really is D65.
	if d := math.Hypot(prim.White.X-color.D65.X, prim.White.Y-color.D65.Y); d > 1e-3 {
		t.Errorf("recovered white point %+v is %g from D65; the chad inversion is wrong", prim.White, d)
	}
}

func TestParseRejectsGarbage(t *testing.T) {
	good := lcmsProfile(t)
	for _, c := range []struct {
		name string
		in   []byte
		want error
	}{
		{"empty", nil, ErrNotProfile},
		{"too short", good[:100], ErrNotProfile},
		{"no acsp", func() []byte { b := append([]byte(nil), good...); copy(b[36:40], "xxxx"); return b }(), ErrNotProfile},
		{"size larger than buffer", func() []byte {
			b := append([]byte(nil), good...)
			binary.BigEndian.PutUint32(b[0:4], 1<<20)
			return b
		}(), ErrMalformed},
		{"size smaller than header", func() []byte {
			b := append([]byte(nil), good...)
			binary.BigEndian.PutUint32(b[0:4], 8)
			return b
		}(), ErrMalformed},
		{"absurd tag count", func() []byte {
			b := append([]byte(nil), good...)
			binary.BigEndian.PutUint32(b[128:132], 1<<24)
			return b
		}(), ErrMalformed},
		{"tag past end", func() []byte {
			b := append([]byte(nil), good...)
			binary.BigEndian.PutUint32(b[132+4:132+8], uint32(len(good)-2))
			return b
		}(), ErrMalformed},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := Parse(c.in)
			if !errors.Is(err, c.want) {
				t.Fatalf("Parse = %v, %v; want an error wrapping %v", p, err, c.want)
			}
			if p != nil {
				t.Errorf("Parse returned %v alongside its error", p)
			}
		})
	}
}

// A profile whose declared size is shorter than the buffer is accepted and
// truncated, because APP2 reassembly and several writers pad the tail. Rejecting
// those would fail on real files for no benefit.
func TestParseToleratesTrailingPadding(t *testing.T) {
	good := lcmsProfile(t)
	padded := append(append([]byte(nil), good...), make([]byte, 64)...)
	p, err := Parse(padded)
	if err != nil {
		t.Fatalf("Parse of a padded profile: %v", err)
	}
	if len(p.Raw) != len(good) {
		t.Errorf("Raw is %d bytes, want the declared %d", len(p.Raw), len(good))
	}
}

// No accessor may panic or read out of bounds on a profile that parsed but is
// otherwise nonsense, and every accessor must be safe on a nil receiver: callers
// will reach for these in error paths.
func TestAccessorsAreSafeOnNilAndEmpty(t *testing.T) {
	var nilP *Profile
	if nilP.Description() != "" || nilP.Copyright() != "" || nilP.HasTag("desc") || nilP.TagSigs() != nil {
		t.Error("nil Profile accessors returned data")
	}
	if _, ok := nilP.WhitePoint(); ok {
		t.Error("nil Profile has a white point")
	}
	if _, _, _, ok := nilP.Colorants(); ok {
		t.Error("nil Profile has colorants")
	}
	if _, ok := nilP.Primaries(); ok {
		t.Error("nil Profile has primaries")
	}
	if _, ok := nilP.ChromaticAdaptation(); ok {
		t.Error("nil Profile has a chad")
	}
	if got := nilP.String(); got == "" {
		t.Error("nil Profile String() is empty")
	}
	if id := nilP.Identify(); id.OK() || id.Space != color.Unknown {
		t.Errorf("nil Profile identified as %v", id)
	}

	// A minimal profile with a valid header and zero tags.
	bare := make([]byte, 132)
	binary.BigEndian.PutUint32(bare[0:4], 132)
	copy(bare[36:40], "acsp")
	copy(bare[16:20], "RGB ")
	copy(bare[20:24], "XYZ ")
	p, err := Parse(bare)
	if err != nil {
		t.Fatalf("Parse of a tagless profile: %v", err)
	}
	if len(p.Tags) != 0 {
		t.Errorf("tagless profile has %d tags", len(p.Tags))
	}
	if _, ok := p.Primaries(); ok {
		t.Error("tagless profile produced primaries")
	}
	if id := p.Identify(); id.OK() {
		t.Errorf("tagless profile identified as %v", id)
	}
}

// Truncating a real profile at every length must never panic, only error. This is
// the shape of the input an interrupted download or a JPEG missing an APP2 chunk
// actually has.
func TestParseNeverPanicsOnTruncation(t *testing.T) {
	good := lcmsProfile(t)
	for n := range len(good) {
		p, err := Parse(good[:n])
		if err == nil && p != nil {
			// A prefix can legitimately parse if the size field is rewritten,
			// but it is not here, so anything that parses must be the whole file.
			if n != len(good) {
				t.Fatalf("a %d-byte prefix of a %d-byte profile parsed", n, len(good))
			}
		}
		if p != nil {
			_ = p.Description()
			_ = p.Identify()
		}
	}
}

func TestS15Fixed16RoundTrips(t *testing.T) {
	for _, v := range []float64{0, 1, -1, 0.9642, 0.8249, 1.04788, -0.05022, 32767.5, -32768} {
		back := s15Fixed16(toS15Fixed16(v))
		if math.Abs(back-v) > 1.0/65536 {
			t.Errorf("s15Fixed16 round trip of %v gave %v", v, back)
		}
	}
	// 1.0 must be exact: it is the identity entry of every chad matrix.
	if toS15Fixed16(1) != 0x00010000 {
		t.Errorf("toS15Fixed16(1) = %#x, want 0x00010000", toS15Fixed16(1))
	}
	// Out-of-range input saturates rather than wrapping. Wrapping would turn a
	// bright colorant negative, which is far worse than clipping it.
	if got := s15Fixed16(toS15Fixed16(1e9)); got < 32767 {
		t.Errorf("toS15Fixed16(1e9) wrapped to %v", got)
	}
	if got := s15Fixed16(toS15Fixed16(-1e9)); got > -32767 {
		t.Errorf("toS15Fixed16(-1e9) wrapped to %v", got)
	}
}

func TestComputeIDMatchesTheEmbeddedOne(t *testing.T) {
	b := builtProfile(t)
	p, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	ok, present := p.CheckID()
	if !present {
		t.Fatal("the built profile carries no ID; Build should have computed one")
	}
	if !ok {
		t.Error("the built profile's ID does not match its contents")
	}
	// Rewriting the fields the spec excludes must not change the ID: that is the
	// entire reason they are excluded.
	for _, r := range [][2]int{{44, 48}, {64, 68}, {84, 100}} {
		mod := append([]byte(nil), b...)
		for i := r[0]; i < r[1]; i++ {
			mod[i] = 0xa5
		}
		id1, _ := ComputeID(b)
		id2, _ := ComputeID(mod)
		if id1 != id2 {
			t.Errorf("scribbling on bytes %d..%d changed the profile ID", r[0], r[1])
		}
	}
	// Changing a colorant must change it.
	mod := append([]byte(nil), b...)
	mod[len(mod)-1] ^= 0xff
	id1, _ := ComputeID(b)
	id2, _ := ComputeID(mod)
	if id1 == id2 {
		t.Error("changing profile data did not change the ID")
	}
	if _, err := ComputeID(nil); !errors.Is(err, ErrNotProfile) {
		t.Errorf("ComputeID(nil) error = %v, want ErrNotProfile", err)
	}
}
