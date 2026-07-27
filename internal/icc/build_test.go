package icc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"testing"
	"time"

	"github.com/invis/arw2uhdr/internal/color"
)

// requiredTags is the tag set ICC.1 requires of a v2 three-component matrix/TRC
// display profile, plus 'chad', which this package always writes.
var requiredTags = []string{
	"desc", "cprt", "wtpt", "rXYZ", "gXYZ", "bXYZ", "rTRC", "gTRC", "bTRC", "chad",
}

// TestBuildProducesAParseableProfileForEverySpace is the round trip that matters:
// whatever Build writes, this package's own parser must be able to take apart again,
// and what it takes apart must be the space that went in.
func TestBuildProducesAParseableProfileForEverySpace(t *testing.T) {
	for _, s := range color.Spaces() {
		t.Run(s.String(), func(t *testing.T) {
			raw, err := Build(BuildOptions{Space: s})
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			p, err := Parse(raw)
			if err != nil {
				t.Fatalf("Parse of our own output: %v", err)
			}

			if got, want := p.Header.Size, uint32(len(raw)); got != want {
				t.Errorf("header size field = %d, file is %d bytes", got, want)
			}
			if got, want := p.Header.Version.String(), "2.1.0"; got != want {
				t.Errorf("version = %s, want %s", got, want)
			}
			if !p.Header.IsRGBMatrix() {
				t.Errorf("IsRGBMatrix() = false (class %q, space %q, pcs %q)",
					p.Header.Class, p.Header.DataSpace, p.Header.PCS)
			}
			for _, sig := range requiredTags {
				if !p.HasTag(sig) {
					t.Errorf("required tag %q is missing; tags are %v", sig, p.TagSigs())
				}
			}
			if got, want := p.Description(), s.Label(); got != want {
				t.Errorf("Description() = %q, want the space label %q", got, want)
			}
			if p.Copyright() == "" {
				t.Error("cprt is empty; ICC requires it to be present and meaningful")
			}

			// The profile ID we wrote must be the MD5 of what we wrote. A single
			// byte out of place anywhere in the file breaks this.
			ok, present := p.CheckID()
			if !present {
				t.Error("no profile ID written")
			} else if !ok {
				t.Error("profile ID does not match the file's own bytes")
			}

			// The white point tag holds D50 because the PCS is D50; the real white
			// lives in chad. Both halves have to be right or the profile renders
			// with a colour cast.
			wp, hasWP := p.WhitePoint()
			if !hasWP {
				t.Fatal("no wtpt tag")
			}
			if d := math.Abs(wp.X-color.D50.X) + math.Abs(wp.Y-color.D50.Y) + math.Abs(wp.Z-color.D50.Z); d > 1e-4 {
				t.Errorf("wtpt = %+v, want D50 %+v (delta %g)", wp, color.D50, d)
			}

			// Undo the D50 adaptation and the original primaries must come back.
			got, ok2 := p.Primaries()
			if !ok2 {
				t.Fatal("Primaries() reported the profile unusable")
			}
			if d := got.MaxChromaDelta(s.Primaries()); d > 2e-5 {
				t.Errorf("recovered primaries differ by %g\n got %+v\nwant %+v", d, got, s.Primaries())
			}
		})
	}
}

// TestBuiltCurveMatchesTheSpacesEOTF checks the direction and the accuracy of the
// sampled curve. Direction first: the tag maps device value to linear light, so
// entry i must be the space's *decode* of i/(n-1). Sampling the encode direction
// instead produces a profile that inverts contrast, and nothing about the file
// structure would show it.
func TestBuiltCurveMatchesTheSpacesEOTF(t *testing.T) {
	for _, s := range color.Spaces() {
		t.Run(s.String(), func(t *testing.T) {
			raw, err := Build(BuildOptions{Space: s})
			if err != nil {
				t.Fatal(err)
			}
			p, err := Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			r, g, b, err := p.TRCs()
			if err != nil {
				t.Fatalf("TRCs: %v", err)
			}
			if r.Kind != CurveTable {
				t.Errorf("rTRC kind = %v, want a sampled table", r.Kind)
			}
			if len(r.Table) != 1024 {
				t.Errorf("default table has %d entries, want 1024", len(r.Table))
			}
			// The three tags share one byte range, so the three parsed curves must
			// be indistinguishable.
			for name, c := range map[string]Curve{"gTRC": g, "bTRC": b} {
				if c.Kind != r.Kind || len(c.Table) != len(r.Table) {
					t.Fatalf("%s differs in shape from rTRC", name)
				}
				for i := range c.Table {
					if c.Table[i] != r.Table[i] {
						t.Fatalf("%s[%d] = %v, rTRC has %v", name, i, c.Table[i], r.Table[i])
					}
				}
			}

			// Accuracy. 1024 entries quantised to 16 bits, sampled off the grid so
			// interpolation error counts too.
			var worst, at float64
			for i := 0; i <= 4000; i++ {
				x := float64(i) / 4000
				want := float64(s.Decode(float32(x)))
				if d := math.Abs(r.Eval(x) - want); d > worst {
					worst, at = d, x
				}
			}
			// The table entries are uint16, so half a quantisation step — 1/131070,
			// about 7.6e-6 — is the floor no sampled curve can beat. Asserting just
			// above it proves the sampling itself contributes nothing measurable,
			// which is the interesting claim; a loose bound would pass even if the
			// table were sampled at the wrong points.
			if worst > 1e-5 {
				t.Errorf("worst curve error %g at x=%g, want <= 1e-5 (the 16-bit quantisation floor)", worst, at)
			}
			t.Logf("%s: worst table-vs-EOTF error %.3g at x=%.4f", s, worst, at)

			// Endpoints must be exact after quantisation: a profile whose curve
			// does not reach 1.0 at 1.0 darkens every white in the image.
			if r.Table[0] != 0 {
				t.Errorf("curve[0] = %v, want 0", r.Table[0])
			}
			if last := r.Table[len(r.Table)-1]; last != 1 {
				t.Errorf("curve[n-1] = %v, want exactly 1", last)
			}
		})
	}
}

// TestBuildIsByteReproducible matters because the profile is embedded in every
// output file: if Build varied run to run, two conversions of the same input would
// produce different bytes for no reason.
func TestBuildIsByteReproducible(t *testing.T) {
	opt := BuildOptions{Space: color.DisplayP3, Description: "P3"}
	a, err := Build(opt)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Build(opt)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("two Build calls with identical options produced different bytes")
	}
	if &a[0] == &b[0] {
		t.Error("Build returned the same backing array twice; callers must be free to modify it")
	}
	// The zero Created must write an all-zero date field rather than "now".
	if date := a[24:36]; !bytes.Equal(date, make([]byte, 12)) {
		t.Errorf("zero Created wrote date field %x, want all zeroes", date)
	}
}

func TestBuildRecordsAnExplicitCreationTime(t *testing.T) {
	when := time.Date(2026, 7, 27, 13, 45, 9, 0, time.UTC)
	raw, err := Build(BuildOptions{Space: color.SRGB, Created: when})
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Header.Created.Equal(when) {
		t.Errorf("Created round-tripped as %v, want %v", p.Header.Created, when)
	}
	// A non-UTC input must be normalised, not written with its local wall clock.
	zone := time.FixedZone("UTC+7", 7*3600)
	raw2, err := Build(BuildOptions{Space: color.SRGB, Created: when.In(zone)})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, raw2) {
		t.Error("the same instant in two zones produced different profiles")
	}
}

func TestBuildRejectsUnusableOptions(t *testing.T) {
	for _, c := range []struct {
		name string
		opt  BuildOptions
		is   error
	}{
		{"zero value", BuildOptions{}, color.ErrUnknownSpace},
		{"unknown space", BuildOptions{Space: color.Unknown}, color.ErrUnknownSpace},
		{"out-of-range space", BuildOptions{Space: color.Space(200)}, color.ErrUnknownSpace},
		{"one curve sample", BuildOptions{Space: color.SRGB, CurveSamples: 1}, nil},
		{"negative curve samples", BuildOptions{Space: color.SRGB, CurveSamples: -8}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, err := Build(c.opt)
			if err == nil {
				t.Fatalf("Build succeeded, returning %d bytes", len(b))
			}
			if b != nil {
				t.Error("Build returned bytes alongside its error")
			}
			if c.is != nil && !errors.Is(err, c.is) {
				t.Errorf("error %v does not wrap %v", err, c.is)
			}
		})
	}
}

func TestBuildHonoursCurveSamples(t *testing.T) {
	for _, n := range []int{2, 16, 256, 4096} {
		raw, err := Build(BuildOptions{Space: color.SRGB, CurveSamples: n})
		if err != nil {
			t.Fatalf("CurveSamples=%d: %v", n, err)
		}
		p, err := Parse(raw)
		if err != nil {
			t.Fatalf("CurveSamples=%d: Parse: %v", n, err)
		}
		c, err := p.TRC("rTRC")
		if err != nil {
			t.Fatalf("CurveSamples=%d: TRC: %v", n, err)
		}
		if len(c.Table) != n {
			t.Errorf("CurveSamples=%d produced a %d-entry table", n, len(c.Table))
		}
	}
}

// TestBuildLayoutIsSpecCompliant checks the structural rules a CMM will enforce:
// tag data starts after the directory, every tag is 4-byte aligned, nothing runs off
// the end, and the three TRC tags genuinely share one range rather than being three
// copies.
func TestBuildLayoutIsSpecCompliant(t *testing.T) {
	raw, err := Build(BuildOptions{Space: color.BT2020})
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	count := binary.BigEndian.Uint32(raw[128:132])
	if int(count) != len(p.Tags) {
		t.Fatalf("tag count field = %d, parsed %d tags", count, len(p.Tags))
	}
	dataStart := 132 + 12*count
	for _, tag := range p.Tags {
		if tag.Offset%4 != 0 {
			t.Errorf("tag %q at offset %d is not 4-byte aligned", tag.Sig, tag.Offset)
		}
		if tag.Offset < dataStart {
			t.Errorf("tag %q at offset %d overlaps the tag directory (ends at %d)", tag.Sig, tag.Offset, dataStart)
		}
		if uint64(tag.Offset)+uint64(tag.Size) > uint64(len(raw)) {
			t.Errorf("tag %q (%d+%d) runs past the %d-byte file", tag.Sig, tag.Offset, tag.Size, len(raw))
		}
	}

	byName := map[string]Tag{}
	for _, tag := range p.Tags {
		byName[tag.Sig] = tag
	}
	r, g, b := byName["rTRC"], byName["gTRC"], byName["bTRC"]
	if r.Offset != g.Offset || r.Offset != b.Offset || r.Size != g.Size || r.Size != b.Size {
		t.Errorf("TRC tags do not share one range: r=%+v g=%+v b=%+v", r, g, b)
	}

	// Expected size, computed rather than asserted as a magic number: header, tag
	// directory, and each tag's data padded to a multiple of four.
	want := 128 + 4 + 12*len(p.Tags)
	seen := map[uint32]bool{}
	for _, tag := range p.Tags {
		if seen[tag.Offset] {
			continue // shared range, counted once
		}
		seen[tag.Offset] = true
		want += (int(tag.Size) + 3) / 4 * 4
	}
	// The final tag needs no trailing padding, so the file may be up to three
	// bytes shorter than the padded sum.
	if len(raw) > want || len(raw) < want-3 {
		t.Errorf("file is %d bytes, expected %d (or up to 3 fewer for unpadded tail)", len(raw), want)
	}
}

// TestBuiltGoldenFileIsUnchanged pins the exact bytes that were validated
// externally. exiftool -validate reported "Validate : OK" on this file and littleCMS
// built a working transform from it; if Build's output drifts, that evidence stops
// applying and the golden file has to be regenerated and re-validated.
func TestBuiltGoldenFileIsUnchanged(t *testing.T) {
	golden := builtProfile(t)
	got, err := Build(BuildOptions{Space: color.SRGB, Description: "sRGB IEC61966-2.1"})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(got, golden) {
		return
	}
	// Report where it diverged; a whole-file dump is useless.
	n := min(len(got), len(golden))
	at := n
	for i := range n {
		if got[i] != golden[i] {
			at = i
			break
		}
	}
	t.Errorf("Build output no longer matches testdata/built_srgb_v2.icc\n"+
		"  lengths: got %d, golden %d\n"+
		"  first difference at byte %d\n"+
		"  if this change is intended, regenerate the golden file AND re-run external validation",
		len(got), len(golden), at)
	if os.Getenv("ICC_DUMP") != "" {
		lo := max(at-16, 0)
		t.Logf("got    [%d:]: % x", lo, got[lo:min(at+16, len(got))])
		t.Logf("golden [%d:]: % x", lo, golden[lo:min(at+16, len(golden))])
	}
}

func TestSRGBProfileIsCachedAndValid(t *testing.T) {
	a := SRGBProfile()
	b := SRGBProfile()
	if len(a) == 0 {
		t.Fatal("SRGBProfile() is empty")
	}
	if &a[0] != &b[0] {
		t.Error("SRGBProfile() rebuilt the profile; it is documented as cached and shared")
	}

	fresh, err := Build(BuildOptions{Space: color.SRGB, Description: "sRGB IEC61966-2.1"})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, fresh) {
		t.Error("SRGBProfile() differs from the equivalent Build call")
	}
	if &a[0] == &fresh[0] {
		t.Error("Build handed back the cached array; a caller mutating it would corrupt SRGBProfile()")
	}

	id, _, err := IdentifyBytes(a)
	if err != nil {
		t.Fatalf("IdentifyBytes: %v", err)
	}
	if id.Space != color.SRGB || id.Confidence != Exact {
		t.Errorf("the built-in profile identifies as %v, want sRGB at Exact confidence", id)
	}
}

// TestBuildSanitisesText guards the v2 text types, which are defined as 7-bit ASCII.
// A UTF-8 profile name written straight into one produces a file that some CMMs read
// and others reject, which is a miserable bug to chase.
func TestBuildSanitisesText(t *testing.T) {
	raw, err := Build(BuildOptions{
		Space:       color.SRGB,
		Description: "café — ünïcode\ttab",
		Copyright:   "© 2026",
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, got string }{
		{"desc", p.Description()},
		{"cprt", p.Copyright()},
	} {
		if c.got == "" {
			t.Errorf("%s came back empty", c.name)
		}
		for i := range len(c.got) {
			if c.got[i] < 0x20 || c.got[i] >= 0x7f {
				t.Errorf("%s = %q holds byte %#x at %d, which is not printable ASCII", c.name, c.got, c.got[i], i)
				break
			}
		}
	}
	if got, want := p.Description(), "caf? ? ?n?code?tab"; got != want {
		t.Errorf("Description() = %q, want %q", got, want)
	}
}
