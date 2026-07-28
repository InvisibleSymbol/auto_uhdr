package arw2uhdr_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	stdcolor "image/color"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/icc"
)

// Review finding S4: the pipeline linearized every base JPEG with the sRGB curve, whatever
// the file said it was. That is right for every image this tool has actually converted —
// all seven samples declare sRGB through EXIF ColorSpace=1 plus InteropIndex "R98" and none
// carries an ICC profile — and wrong, in a way that tints highlights rather than merely
// shifting brightness, for a Display P3 or Adobe RGB base.
//
// A fix nobody can exercise is a fix nobody can trust, so the tests below do two separate
// jobs. The first pair pins the sRGB path: the new indirection has to be bit-identical to
// the old constant one, or "fixing" the latent case would have broken the live one. The
// rest synthesize a base this project has never seen — a real JPEG carrying a real Display
// P3 or Adobe RGB ICC profile — and check that the conversion notices, acts on it, and says
// so in the result.

// TestSpaceDecodeMatchesTheOldSRGBConstant proves the S4 rework cannot have moved the
// shipped path. converter.linearizeBase now calls color.Space.Decode where it used to call
// color.SRGBDecode; if those differ anywhere, every sRGB conversion changed.
func TestSpaceDecodeMatchesTheOldSRGBConstant(t *testing.T) {
	// Every value an 8-bit JPEG sample can take, plus a fine sweep for the region either
	// side of the curve's linear/power join at 0.04045 where an implementation difference
	// would hide.
	vals := make([]float32, 0, 256+20001+4)
	for i := range 256 {
		vals = append(vals, float32(i)/255)
	}
	for i := range 20001 {
		vals = append(vals, float32(i)*0.00001) // 0 .. 0.2 in 1e-5 steps
	}
	vals = append(vals, -0.5, -1e-9, 1+1e-7, 2)
	for _, v := range vals {
		if got, want := color.SRGB.Decode(v), color.SRGBDecode(v); got != want {
			t.Fatalf("SRGB.Decode(%v) = %v, SRGBDecode = %v: the S4 indirection changed the "+
				"shipped sRGB path, so every conversion this tool has ever done moved", v, got, want)
		}
	}
}

// TestSRGBBaseNeedsNoPrimariesMatrix pins the other half of the shipped path.
// converter.toBasePrimaries returns its input untouched when the matrix is the identity, so
// this is what makes the S4 rework free — in allocation and in bits — for an sRGB base.
//
// It also checks the negative: the matrix must NOT be the identity for the spaces the fix
// exists for, or the guard would be skipping the conversion for everyone.
func TestSRGBBaseNeedsNoPrimariesMatrix(t *testing.T) {
	for _, s := range []color.Space{color.SRGB, color.LinearSRGB} {
		if m := color.LinearMatrix(color.WorkingSpace, s); m != color.Identity3 {
			t.Errorf("LinearMatrix(working, %v) = %v, want the identity: an sRGB base shares "+
				"the working space's primaries, so moving onto them must be a no-op", s, m)
		}
	}
	for _, s := range []color.Space{color.DisplayP3, color.AdobeRGB, color.BT2020} {
		if m := color.LinearMatrix(color.WorkingSpace, s); m == color.Identity3 {
			t.Errorf("LinearMatrix(working, %v) is the identity, so the raw would never be "+
				"moved onto a %v base's primaries and the guard proves nothing", s, s)
		}
	}
}

// embedICCProfile returns jpg with prof inserted as an APP2 "ICC_PROFILE" segment,
// immediately after SOI. Profiles built here are well under one segment, so the chunk
// numbering is the trivial 1-of-1 case.
func embedICCProfile(t *testing.T, jpg, prof []byte) []byte {
	t.Helper()
	const hdr = "ICC_PROFILE\x00"
	body := make([]byte, 0, len(hdr)+2+len(prof))
	body = append(body, hdr...)
	body = append(body, 1, 1) // chunk 1 of 1
	body = append(body, prof...)
	if len(body)+2 > 0xFFFF {
		t.Fatalf("profile too large for one APP2 segment (%d bytes); this helper does not split", len(prof))
	}
	seg := make([]byte, 0, 4+len(body))
	seg = append(seg, 0xFF, 0xE2)
	seg = binary.BigEndian.AppendUint16(seg, uint16(len(body)+2))
	seg = append(seg, body...)

	if len(jpg) < 2 || jpg[0] != 0xFF || jpg[1] != 0xD8 {
		t.Fatalf("not a JPEG: % x", jpg[:min(4, len(jpg))])
	}
	out := make([]byte, 0, len(jpg)+len(seg))
	out = append(out, jpg[:2]...)
	out = append(out, seg...)
	return append(out, jpg[2:]...)
}

// writeTaggedJPEG writes a small JPEG whose pixels run from black to clipping and which
// declares space through a real embedded ICC profile. It returns the path.
//
// The gradient matters: the whole point of S4 is that the transfer function differs most in
// the highlights, so a flat patch would let a wrong decode pass.
func writeTaggedJPEG(t *testing.T, path string, w, h int, space color.Space) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			v := float64(x) / float64(w-1)
			img.Set(x, y, stdcolor.RGBA{
				uint8(min(v*300, 255)), uint8(v * 255), uint8(min(v*180+40, 255)), 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	prof, err := icc.Build(icc.BuildOptions{Space: space})
	if err != nil {
		t.Fatalf("building a %v profile: %v", space, err)
	}
	if err := os.WriteFile(path, embedICCProfile(t, buf.Bytes(), prof), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestSynthesizedProfileIsIdentifiedBack checks the fixture before anything is built on it.
// If icc.Build and icc.IdentifyJPEG did not round-trip, every test below would be measuring
// the sRGB fallback and passing for the wrong reason.
func TestSynthesizedProfileIsIdentifiedBack(t *testing.T) {
	for _, space := range []color.Space{color.DisplayP3, color.AdobeRGB, color.BT2020} {
		p := filepath.Join(t.TempDir(), "tagged.jpg")
		writeTaggedJPEG(t, p, 24, 16, space)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		id := icc.IdentifyJPEG(b)
		if id.Space != space {
			t.Fatalf("a JPEG tagged %v identifies as %v (%s): the fixture does not carry the "+
				"profile it claims to, so the S4 tests below would prove nothing",
				space, id.Space, id.String())
		}
	}
}

// colourStages returns a Converter wired with the synthetic decoder/corrector from
// arw2uhdr_test.go and the real renderer and encoder, so the colour decisions under test are
// the shipped ones.
func colourStages(o arw2uhdr.Options, w, h int) *arw2uhdr.Converter {
	c := arw2uhdr.New(o)
	c.Decoder = fakeDecoder{w: w, h: h}
	c.Corrector = identityCorrector{}
	c.Registrar = nil // the synthetic raw is already on the base's grid
	return c
}

func convertTagged(t *testing.T, o arw2uhdr.Options, space color.Space) (*arw2uhdr.Result, []byte) {
	t.Helper()
	const w, h = 48, 32
	dir := t.TempDir()
	in := filepath.Join(dir, "in.jpg")
	out := filepath.Join(dir, "out.jpg")
	writeTaggedJPEG(t, in, w, h, space)

	res, err := colourStages(o, w, h).Convert(t.Context(),
		arw2uhdr.Input{ARW: filepath.Join(dir, "nonexistent.ARW"), JPEG: in, Output: out})
	if err != nil {
		t.Fatalf("converting a %v base: %v", space, err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return res, data
}

// TestBaseSpaceIsIdentifiedAndReported is the visible half of S4: the conversion says which
// space it decided on, so "the file did not say and sRGB was assumed" stops being silent.
func TestBaseSpaceIsIdentifiedAndReported(t *testing.T) {
	for _, tc := range []struct {
		space color.Space
		want  arw2uhdr.ColorSpace
	}{
		{color.DisplayP3, arw2uhdr.SpaceDisplayP3},
		{color.AdobeRGB, arw2uhdr.SpaceAdobeRGB},
		{color.SRGB, arw2uhdr.SpaceSRGB},
	} {
		t.Run(tc.want.String(), func(t *testing.T) {
			res, _ := convertTagged(t, arw2uhdr.DefaultOptions(), tc.space)
			if res.BaseSpace != tc.want {
				t.Errorf("Result.BaseSpace = %v, want %v: the base's own profile was ignored",
					res.BaseSpace, tc.want)
			}
		})
	}
}

// TestNonSRGBBaseRendersDifferently is the load-bearing one. Identifying the space and then
// linearizing with the sRGB curve anyway would pass every check above; this measures that
// the identification actually reaches the pixels, by converting the same file twice and
// differing only in what the base is taken to be.
func TestNonSRGBBaseRendersDifferently(t *testing.T) {
	for _, space := range []color.Space{color.DisplayP3, color.AdobeRGB} {
		t.Run(space.String(), func(t *testing.T) {
			auto := arw2uhdr.DefaultOptions() // identifies the embedded profile
			forced := arw2uhdr.DefaultOptions()
			forced.SourceSpace = arw2uhdr.SpaceSRGB // the old unconditional behaviour

			resAuto, dataAuto := convertTagged(t, auto, space)
			resForced, dataForced := convertTagged(t, forced, space)

			if resForced.BaseSpace != arw2uhdr.SpaceSRGB {
				t.Fatalf("SourceSpace did not override the file: BaseSpace = %v", resForced.BaseSpace)
			}
			if bytes.Equal(dataAuto, dataForced) {
				t.Fatalf("a %v base and the same file read as sRGB produce byte-identical "+
					"output: the resolved space is reported but not acted on, which is "+
					"finding S4 unfixed with a label on it", space)
			}
			t.Logf("%v: %d bytes as %v vs %d bytes read as sRGB; max boost %.4f vs %.4f stops",
				space, len(dataAuto), space, len(dataForced),
				resAuto.MaxBoostStops, resForced.MaxBoostStops)
		})
	}
}

// TestOutputIsTaggedWithTheResolvedSpace closes the loop: a base that came in as Display P3
// must not go out labelled sRGB, or the file this tool writes is the ambiguous one.
func TestOutputIsTaggedWithTheResolvedSpace(t *testing.T) {
	for _, space := range []color.Space{color.DisplayP3, color.AdobeRGB, color.SRGB} {
		t.Run(space.String(), func(t *testing.T) {
			_, data := convertTagged(t, arw2uhdr.DefaultOptions(), space)
			if id := icc.IdentifyJPEG(data); id.Space != space {
				t.Errorf("output of a %v base identifies as %v (%s)", space, id.Space, id.String())
			}
		})
	}
}

// TestSourceSpaceOverridesTheFilesOwnClaim covers the escape hatch the option exists for: a
// file whose metadata is known to be wrong. The override has to beat an embedded profile,
// which is otherwise the most authoritative evidence there is.
func TestSourceSpaceOverridesTheFilesOwnClaim(t *testing.T) {
	o := arw2uhdr.DefaultOptions()
	o.SourceSpace = arw2uhdr.SpaceAdobeRGB
	res, _ := convertTagged(t, o, color.DisplayP3)
	if res.BaseSpace != arw2uhdr.SpaceAdobeRGB {
		t.Errorf("BaseSpace = %v with SourceSpace = AdobeRGB on a Display P3 file, want "+
			"AdobeRGB: an explicit override must outrank the file's own profile", res.BaseSpace)
	}
}

// TestColorSpaceTextRoundTrip covers the marshalling a config file or a CLI flag needs.
// The zero value has to survive it too: SpaceAuto is "identify it", not an error.
func TestColorSpaceTextRoundTrip(t *testing.T) {
	all := append([]arw2uhdr.ColorSpace{arw2uhdr.SpaceAuto}, arw2uhdr.Spaces()...)
	for _, s := range all {
		b, err := s.MarshalText()
		if err != nil {
			t.Fatalf("MarshalText(%v): %v", s, err)
		}
		var got arw2uhdr.ColorSpace
		if err := got.UnmarshalText(b); err != nil {
			t.Fatalf("UnmarshalText(%q): %v", b, err)
		}
		if got != s {
			t.Errorf("%v marshalled to %q and came back as %v", s, b, got)
		}
	}
	var bad arw2uhdr.ColorSpace
	if err := bad.UnmarshalText([]byte("rec709ish")); err == nil {
		t.Error("UnmarshalText accepted an unknown space; a typo in a config file would " +
			"silently select whatever the zero value means")
	}
}

// TestInvalidSourceSpaceIsRejected: Options.Validate has to refuse a space the pipeline
// cannot linearize through, rather than fall through to sRGB. Finding A4's failure mode is
// silent success.
func TestInvalidSourceSpaceIsRejected(t *testing.T) {
	o := arw2uhdr.DefaultOptions()
	o.SourceSpace = arw2uhdr.ColorSpace(99)
	err := o.Validate()
	if err == nil {
		t.Fatal("Validate accepted SourceSpace = 99")
	}
	if _, cerr := arw2uhdr.New(o).Convert(context.Background(),
		arw2uhdr.Input{ARW: "a", JPEG: "b", Output: "c"}); cerr == nil {
		t.Fatal("Convert ran with an invalid SourceSpace")
	}
}

// TestLumaWeightsDifferBySpace is a sanity check on the reason any of this matters
// downstream: the gain map and the HDR build weight luma by the base's primaries, and if
// every space produced the same weights, threading the space through them would be
// ceremony. BT.2020's green is far enough from sRGB's for the difference to be obvious.
func TestLumaWeightsDifferBySpace(t *testing.T) {
	base := color.SRGB.LumaWeights()
	for _, s := range []color.Space{color.DisplayP3, color.AdobeRGB, color.BT2020} {
		w := s.LumaWeights()
		var d float64
		for i := range 3 {
			d = math.Max(d, math.Abs(w[i]-base[i]))
		}
		if d == 0 {
			t.Errorf("%v has sRGB's luma weights exactly", s)
		}
		t.Logf("%-10v luma weights %v (max delta from sRGB %.4f)", s, w, d)
	}
}
