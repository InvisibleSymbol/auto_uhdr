package ultrahdr

import (
	"slices"
	"strings"
	"testing"

	"github.com/invis/arw2uhdr/internal/gainmap"
)

// TestXMPFormDistinguishesAttributeFromElement is the S5 regression: the old check was
// bytes.Contains, which cannot tell hdrgm:GainMapMax="1.5" from <hdrgm:GainMapMax>, and both
// spellings contain the substring "GainMapMax". A parser has to see the difference, because
// the two are read by disjoint sets of software.
func TestXMPFormDistinguishesAttributeFromElement(t *testing.T) {
	attr := gainmap.Metadata{
		MaxLog2: [3]float64{1.5, 1.5, 1.5}, Gamma: [3]float64{1, 1, 1}, CapacityMax: 1.5,
	}
	elem := attr
	elem.MultiChannel = true
	elem.MaxLog2 = [3]float64{1.5, 1.6, 1.7}

	attrXMP := []byte(gainmapHdrgmXMP(attr))
	elemXMP := []byte(gainmapHdrgmXMP(elem))

	// The premise: substring matching sees the two as identical.
	for _, x := range [][]byte{attrXMP, elemXMP} {
		if !strings.Contains(string(x), "GainMapMax") {
			t.Fatal("fixture does not contain GainMapMax at all")
		}
	}

	a, err := parseXMPGainMap(attrXMP)
	if err != nil {
		t.Fatal(err)
	}
	e, err := parseXMPGainMap(elemXMP)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Form("GainMapMax"); got != PropAttribute {
		t.Errorf("single-channel GainMapMax read as %v, want attribute", got)
	}
	if got := e.Form("GainMapMax"); got != PropElement {
		t.Errorf("multi-channel GainMapMax read as %v, want element", got)
	}
	// HDRCapacityMax is an attribute in both, which is what makes the divergence subtle:
	// the packet is half-readable rather than obviously wrong.
	for _, x := range []XMPGainMap{a, e} {
		if got := x.Form("HDRCapacityMax"); got != PropAttribute {
			t.Errorf("HDRCapacityMax read as %v, want attribute", got)
		}
	}
	if a.Version != "1.0" || e.Version != "1.0" {
		t.Errorf("hdrgm:Version read as %q / %q, want 1.0", a.Version, e.Version)
	}
	// Element form carries three values; attribute form carries one. That asymmetry is the
	// reason the two forms exist.
	if got := len(e.Values["GainMapMax"]); got != 3 {
		t.Errorf("element form yielded %d values, want 3", got)
	}
	if got := len(a.Values["GainMapMax"]); got != 1 {
		t.Errorf("attribute form yielded %d values, want 1", got)
	}
	if got := e.Values["GainMapMax"]; !slices.Equal(got, []string{"1.5", "1.6", "1.7"}) {
		t.Errorf("element values = %q, want the three encoded maxima", got)
	}
}

// A prefix is a local choice of the writing file, so the parser must key on the namespace URI.
func TestXMPParserIsPrefixAgnostic(t *testing.T) {
	packet := []byte(`<x:xmpmeta xmlns:x="adobe:ns:meta/">` +
		`<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">` +
		`<rdf:Description rdf:about="" xmlns:gm="http://ns.adobe.com/hdr-gain-map/1.0/" ` +
		`gm:Version="1.0" gm:GainMapMax="2.5" gm:HDRCapacityMax="2.5"/>` +
		`</rdf:RDF></x:xmpmeta>`)
	x, err := parseXMPGainMap(packet)
	if err != nil {
		t.Fatal(err)
	}
	if x.Form("GainMapMax") != PropAttribute {
		t.Errorf("a gm:-prefixed packet was not recognised: %+v", x.Forms)
	}
	if x.Version != "1.0" {
		t.Errorf("Version = %q, want 1.0", x.Version)
	}
	c := compatibilityOf(x, false)
	if !c.Universal() {
		t.Errorf("an attribute-form packet with a different prefix should be universally "+
			"readable, got %v", c)
	}
}

// The compatibility verdicts, stated directly against the table they encode.
func TestCompatibilityVerdicts(t *testing.T) {
	attr := XMPGainMap{
		Version: "1.0",
		Forms: map[string]PropForm{
			"Version": PropAttribute, "GainMapMax": PropAttribute,
			"HDRCapacityMax": PropAttribute, "GainMapMin": PropAttribute,
		},
	}
	elem := XMPGainMap{
		Version: "1.0",
		Forms: map[string]PropForm{
			"Version": PropAttribute, "GainMapMax": PropElement,
			"HDRCapacityMax": PropAttribute, "GainMapMin": PropElement,
		},
	}
	for _, tc := range []struct {
		name       string
		x          XMPGainMap
		iso        bool
		form       PropForm
		skia       bool
		luhdr      bool
		luhdrXMP   bool
		wantWarn   string
		wantUnivsl bool
	}{
		{"attribute form", attr, false, PropAttribute, true, true, true, "", true},
		{"attribute form + iso", attr, true, PropAttribute, true, true, true, "", true},
		{"element only", elem, false, PropElement, true, false, false, WarnElementOnlyXMP, false},
		{"element + iso", elem, true, PropElement, true, true, false, WarnElementOnlyXMPWithISO, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := compatibilityOf(tc.x, tc.iso)
			if c.XMPForm != tc.form {
				t.Errorf("XMPForm = %v, want %v", c.XMPForm, tc.form)
			}
			if c.Skia != tc.skia || c.LibUltraHDR != tc.luhdr || c.LibUltraHDRXMP != tc.luhdrXMP {
				t.Errorf("readers: Skia=%v libultrahdr=%v libultrahdrXMP=%v, want %v/%v/%v",
					c.Skia, c.LibUltraHDR, c.LibUltraHDRXMP, tc.skia, tc.luhdr, tc.luhdrXMP)
			}
			if c.Warning != tc.wantWarn {
				t.Errorf("Warning = %q, want %q", c.Warning, tc.wantWarn)
			}
			if c.Universal() != tc.wantUnivsl {
				t.Errorf("Universal() = %v, want %v", c.Universal(), tc.wantUnivsl)
			}
		})
	}
}

// A packet missing a property libultrahdr requires must name it, so the operator can act.
func TestCompatibilityNamesMissingAttributes(t *testing.T) {
	x := XMPGainMap{Version: "1.0", Forms: map[string]PropForm{"Version": PropAttribute}}
	c := compatibilityOf(x, false)
	if !slices.Contains(c.MissingAttrs, "GainMapMax") ||
		!slices.Contains(c.MissingAttrs, "HDRCapacityMax") {
		t.Errorf("MissingAttrs = %v, want both GainMapMax and HDRCapacityMax", c.MissingAttrs)
	}
	if !strings.Contains(c.Warning, "hdrgm:GainMapMax") {
		t.Errorf("Warning does not name the missing property: %q", c.Warning)
	}
	if c.Skia {
		t.Error("Skia = true for a packet with no GainMapMax in any form")
	}
}

// End to end through the encoder: the report must describe the file the encoder just wrote.
func TestVerifyReportOnEncodedFiles(t *testing.T) {
	base := realisticBase(t, 64, 48, false)
	gm, lumMeta := sampleGainMap(24, 16)
	rgb := rgbMeta()

	for _, tc := range []struct {
		name     string
		meta     gainmap.Metadata
		iso      bool
		form     PropForm
		luhdr    bool
		luhdrXMP bool
		warn     string
	}{
		{"luminance", lumMeta, true, PropAttribute, true, true, ""},
		{"rgb+iso", rgb, true, PropElement, true, false, WarnElementOnlyXMPWithISO},
		{"rgb-no-iso", rgb, false, PropElement, false, false, WarnElementOnlyXMP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := DefaultOptions()
			o.NoISO21496 = !tc.iso
			data, err := Encode(base, gm, tc.meta, o)
			if err != nil {
				t.Fatal(err)
			}
			c, err := VerifyReport(data)
			if err != nil {
				t.Fatalf("VerifyReport rejected a file this package just wrote: %v", err)
			}
			if c.XMPForm != tc.form {
				t.Errorf("XMPForm = %v, want %v", c.XMPForm, tc.form)
			}
			if c.HasISO21496 != tc.iso {
				t.Errorf("HasISO21496 = %v, want %v", c.HasISO21496, tc.iso)
			}
			if c.LibUltraHDR != tc.luhdr || c.LibUltraHDRXMP != tc.luhdrXMP {
				t.Errorf("libultrahdr=%v XMP-only=%v, want %v/%v",
					c.LibUltraHDR, c.LibUltraHDRXMP, tc.luhdr, tc.luhdrXMP)
			}
			if !c.Skia {
				t.Error("Skia = false for a file this encoder wrote")
			}
			if c.Warning != tc.warn {
				t.Errorf("Warning = %q, want %q", c.Warning, tc.warn)
			}
			// Verify keeps its old contract: structural validity only, no error for a
			// file that merely has a compatibility caveat.
			if err := Verify(data); err != nil {
				t.Errorf("Verify: %v", err)
			}
		})
	}
}

// Verify's rejections must survive the rewrite: it is the CLI's structural gate.
func TestVerifyStillRejectsBrokenFiles(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"garbage", []byte{0, 1, 2}},
		{"plain jpeg", tinyJPEG(t, 16, 16)},
		{"truncated", sampleUltraHDR(t)[:200]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := Verify(tc.data); err == nil {
				t.Error("Verify accepted it")
			}
			if _, err := VerifyReport(tc.data); err == nil {
				t.Error("VerifyReport accepted it")
			}
		})
	}
	// A file whose appended gain map has been truncated must be caught by the MPF size
	// check, not silently reported as fine.
	good := sampleUltraHDR(t)
	if err := Verify(good[:len(good)-64]); err == nil {
		t.Error("Verify accepted a file whose gain map is shorter than the MPF index declares")
	}
}

// hdrgmPropNames is used to format reports; it must list the required set first and not
// duplicate the properties that appear in both groups.
func TestHDRGMPropNames(t *testing.T) {
	names := hdrgmPropNames()
	for i, want := range hdrgmRequiredAttrs {
		if names[i] != want {
			t.Errorf("names[%d] = %q, want %q", i, names[i], want)
		}
	}
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			t.Errorf("%q listed twice", n)
		}
		seen[n] = true
	}
	for _, p := range hdrgmValueProps {
		if !seen[p] {
			t.Errorf("%q missing from the property list", p)
		}
	}
}

func TestPropFormString(t *testing.T) {
	for form, want := range map[PropForm]string{
		PropAbsent: "absent", PropAttribute: "attribute", PropElement: "element",
	} {
		if got := form.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", form, got, want)
		}
	}
}
