package ultrahdr

import (
	"fmt"
	"slices"
	"strings"
)

// The warning texts a caller surfaces when a file's gain-map metadata is not universally
// readable. They are exported so the CLI prints exactly the diagnosis this package made,
// rather than a paraphrase that drifts from it.
const (
	// WarnElementOnlyXMP is the hard case: per-channel metadata in XMP element form and no
	// ISO 21496-1 block to fall back on. libultrahdr cannot read the file at all.
	WarnElementOnlyXMP = "this file's gain-map metadata is written only as XMP elements " +
		"(rdf:Seq lists), which Skia — Chrome, and Android's ImageDecoder — reads but " +
		"libultrahdr does not: its XMP reader looks at rdf:Description attributes only, so " +
		"tools built on it will report a missing hdrgm:GainMapMax. Re-encode with a " +
		"single-channel gain map, or with the ISO 21496-1 metadata segment enabled."

	// WarnElementOnlyXMPWithISO is the soft case: element-form XMP, but the ISO 21496-1
	// block carries the same values and libultrahdr v1.4.0+ prefers it.
	WarnElementOnlyXMPWithISO = "this file's gain-map metadata is written as XMP elements " +
		"(rdf:Seq lists) plus an ISO 21496-1 segment. Current readers are fine — libultrahdr " +
		"v1.4.0 and later read the ISO segment in preference to the XMP — but a build older " +
		"than that reads XMP attributes only and will report a missing hdrgm:GainMapMax."

	// WarnMissingRequiredAttrs covers a file that is missing hdrgm properties libultrahdr
	// treats as mandatory, in any form.
	WarnMissingRequiredAttrs = "this file is missing gain-map metadata that libultrahdr " +
		"requires as an rdf:Description attribute"
)

// Compatibility reports which families of gain-map parser can read an encoded file.
//
// The families genuinely diverge; this is not a hypothetical. The hdrgm XMP schema allows a
// property to be written either as an attribute on rdf:Description or as a child element
// holding an rdf:Seq, and a per-channel (RGB) gain map can only use the second form, because
// an attribute holds one value and an RGB map needs three.
//
//   - Skia — Chrome, and Android's ImageDecoder — accepts both. src/codec/SkXmp.cpp:196-269,
//     get_attr_float3_as_list, reads an rdf:Seq of three and falls back to a scalar attribute.
//   - libultrahdr accepts only the first. Its XMPXmlHandler (lib/src/jpegrutils.cpp) collects
//     attribute values during parsing and never inspects element content, so an element-only
//     packet fails with "could not find attribute hdrgm:GainMapMax".
//
// Since v1.4.0 libultrahdr also reads an ISO 21496-1 binary metadata block, and reads it in
// preference to the XMP (JpegR::parseGainMapMetadata, lib/src/jpegr.cpp). Writing that block
// is therefore what lets a per-channel gain map be read by both families at once, which is
// why [Options] writes it by default.
type Compatibility struct {
	// XMPForm is how the gain map's hdrgm value properties are written: [PropAttribute]
	// when they are all attributes, [PropElement] when any of them is an element,
	// [PropAbsent] when there is no hdrgm metadata at all.
	XMPForm PropForm

	// ElementOnly names the hdrgm properties present only in element form, in the order
	// they appear in the schema. This is what libultrahdr's XMP reader cannot see.
	ElementOnly []string

	// MissingAttrs names the hdrgm properties libultrahdr requires as attributes and could
	// not find as such — the direct cause of the error it would report.
	MissingAttrs []string

	// HasISO21496 reports whether the gain map carries an ISO 21496-1 metadata segment.
	HasISO21496 bool

	// Skia reports whether Skia-based readers (Chrome, Android ImageDecoder) can read the
	// gain-map metadata.
	Skia bool

	// LibUltraHDRXMP reports whether libultrahdr's XMP path alone can read it — i.e.
	// whether a build predating ISO 21496-1 support, or one invoked so that only the XMP
	// is consulted, would succeed.
	LibUltraHDRXMP bool

	// LibUltraHDR reports whether libultrahdr v1.4.0 or later can read it, by either path.
	LibUltraHDR bool

	// Warning is the operator-facing text for whatever is wrong, or "" when every family
	// can read the file. It is one of the exported Warn* constants, possibly with detail
	// appended.
	Warning string
}

// Universal reports whether every parser family covered here can read the file.
func (c Compatibility) Universal() bool { return c.Skia && c.LibUltraHDR && c.LibUltraHDRXMP }

// String renders the report as one line, for logs and -v output.
func (c Compatibility) String() string {
	readers := make([]string, 0, 3)
	for _, r := range []struct {
		ok   bool
		name string
	}{
		{c.Skia, "Skia/Chrome/Android"},
		{c.LibUltraHDR, "libultrahdr>=1.4"},
		{c.LibUltraHDRXMP, "libultrahdr XMP-only"},
	} {
		if r.ok {
			readers = append(readers, r.name)
		}
	}
	if len(readers) == 0 {
		readers = append(readers, "none")
	}
	return fmt.Sprintf("hdrgm XMP in %s form, ISO 21496-1 %s; readable by: %s",
		c.XMPForm, map[bool]string{true: "present", false: "absent"}[c.HasISO21496],
		strings.Join(readers, ", "))
}

// compatibilityOf works out which parsers can read a gain map, given its parsed XMP and
// whether an ISO 21496-1 segment rides alongside.
func compatibilityOf(x XMPGainMap, hasISO bool) Compatibility {
	c := Compatibility{HasISO21496: hasISO, XMPForm: PropAbsent}

	anyPresent, anyElement, allAttribute := false, false, true
	for _, p := range hdrgmValueProps {
		switch x.Form(p) {
		case PropElement:
			anyPresent, anyElement, allAttribute = true, true, false
			c.ElementOnly = append(c.ElementOnly, p)
		case PropAttribute:
			anyPresent = true
		case PropAbsent:
			// An absent optional property does not decide the form either way.
		}
	}
	switch {
	case anyElement:
		c.XMPForm = PropElement
	case anyPresent && allAttribute:
		c.XMPForm = PropAttribute
	}

	for _, p := range hdrgmRequiredAttrs {
		if x.Form(p) != PropAttribute {
			c.MissingAttrs = append(c.MissingAttrs, p)
		}
	}

	// Skia reads a property in either form, so it needs the required set present at all.
	c.Skia = true
	for _, p := range hdrgmRequiredAttrs {
		if x.Form(p) == PropAbsent {
			c.Skia = false
		}
	}
	c.LibUltraHDRXMP = len(c.MissingAttrs) == 0
	c.LibUltraHDR = c.LibUltraHDRXMP || hasISO

	switch {
	case len(c.MissingAttrs) == 0:
		// Nothing to say: every family reads attribute-form metadata.
	case len(c.ElementOnly) > 0 && hasISO:
		c.Warning = WarnElementOnlyXMPWithISO
	case len(c.ElementOnly) > 0:
		c.Warning = WarnElementOnlyXMP
	default:
		c.Warning = fmt.Sprintf("%s: %s", WarnMissingRequiredAttrs,
			strings.Join(prefixed(c.MissingAttrs), ", "))
	}
	return c
}

// prefixed re-attaches the conventional hdrgm: prefix for display. The parser matches on
// namespace URI, but every error message and every spec document a reader will consult
// spells these properties with the prefix.
func prefixed(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, "hdrgm:"+n)
	}
	return out
}

// VerifyReport verifies an Ultra HDR file and reports which parser families can read its
// gain-map metadata. It is [Verify] plus the answer to "and will it actually open".
//
// A non-nil error means the file is not a well-formed Ultra HDR container; the returned
// Compatibility is then whatever could be determined before the failure, which for a
// structural failure is nothing.
func VerifyReport(data []byte) (Compatibility, error) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return Compatibility{}, errNotJPEG
	}
	primary := findXMPPacket(data)
	if primary == nil {
		return Compatibility{}, fmt.Errorf("missing GContainer XMP: the primary image has no XMP packet")
	}
	if !hasGContainerGainMap(primary) {
		return Compatibility{}, fmt.Errorf("the primary image's XMP declares no GContainer item " +
			"with Item:Semantic=\"GainMap\"")
	}
	gmAbs, size1, err := locateGainMap(data)
	if err != nil {
		return Compatibility{}, err
	}
	if gmAbs+size1 != len(data) {
		return Compatibility{}, fmt.Errorf("MPF image-2 size mismatch: %d+%d != %d",
			gmAbs, size1, len(data))
	}

	gm := data[gmAbs:]
	packet := findXMPPacket(gm)
	if packet == nil {
		return Compatibility{}, fmt.Errorf("the gain map carries no XMP packet")
	}
	x, err := parseXMPGainMap(packet)
	if err != nil {
		return Compatibility{}, fmt.Errorf("the gain map's XMP will not parse: %w", err)
	}
	if x.Version == "" {
		return Compatibility{}, fmt.Errorf("the gain map's XMP has no hdrgm:Version")
	}

	iso := findISOGainMapMetadata(gm)
	// A version-only stub carries no gain-map values, so it does not make the file readable
	// by libultrahdr's ISO path; only a full payload counts.
	hasISO := len(iso) > 4
	c := compatibilityOf(x, hasISO)

	// The XMP must still carry the values themselves, in one form or the other, or there is
	// no metadata to read by any route.
	for _, p := range []string{"GainMapMax", "HDRCapacityMax"} {
		if x.Form(p) == PropAbsent && !hasISO {
			return c, fmt.Errorf("gain map missing hdrgm:%s metadata", p)
		}
	}
	if hasISO {
		if _, err := decodeISOPayload(iso); err != nil {
			return c, fmt.Errorf("the gain map's ISO 21496-1 segment will not parse: %w", err)
		}
	}
	return c, nil
}

// hdrgmPropNames returns every hdrgm property the parser knows about, required first, in a
// stable order. Used by tests and by callers formatting a report.
func hdrgmPropNames() []string {
	names := slices.Clone(hdrgmRequiredAttrs)
	for _, p := range hdrgmValueProps {
		if !slices.Contains(names, p) {
			names = append(names, p)
		}
	}
	return names
}
