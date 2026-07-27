package ultrahdr

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
)

// hdrgmNS is the Adobe gain-map namespace. Properties are matched by resolved namespace URI
// rather than by the "hdrgm:" prefix, because a prefix is a local choice of the file that
// wrote the packet and another writer may pick a different one for the same namespace.
const hdrgmNS = "http://ns.adobe.com/hdr-gain-map/1.0/"

// PropForm is how one hdrgm property is written in an XMP packet. The distinction is not
// cosmetic: it decides which parsers can read the file. See [Compatibility].
type PropForm uint8

// The three states a gain-map property can be in.
const (
	// PropAbsent means the property is not in the packet at all.
	PropAbsent PropForm = iota
	// PropAttribute means it is an attribute on rdf:Description, e.g.
	// hdrgm:GainMapMax="1.5". Every known parser reads this form.
	PropAttribute
	// PropElement means it is a child element, e.g.
	// <hdrgm:GainMapMax><rdf:Seq><rdf:li>1.5</rdf:li>...</rdf:Seq></hdrgm:GainMapMax>.
	// This is the only form that can carry three per-channel values, and libultrahdr
	// cannot read it.
	PropElement
)

func (f PropForm) String() string {
	switch f {
	case PropAttribute:
		return "attribute"
	case PropElement:
		return "element"
	default:
		return "absent"
	}
}

// XMPGainMap is what an hdrgm XMP packet was found to contain: for each property, whether it
// is present and in which form, plus the values themselves where they could be read.
//
// It is produced by parsing the packet with encoding/xml rather than by substring matching.
// Substring matching cannot tell hdrgm:GainMapMax="1.5" from <hdrgm:GainMapMax>, and those
// two spellings are read by disjoint sets of software, so a check built on it reports a file
// as fine when half the ecosystem cannot open it.
type XMPGainMap struct {
	Version string // hdrgm:Version, "" if absent

	// Forms records, per property name (the local name inside the hdrgm namespace, e.g.
	// "GainMapMax"), how that property was written.
	Forms map[string]PropForm

	// Values holds the parsed value lists, one entry per channel. An attribute-form scalar
	// yields one entry; an rdf:Seq of three yields three.
	Values map[string][]string
}

// Form reports how prop was written, or [PropAbsent].
func (x XMPGainMap) Form(prop string) PropForm { return x.Forms[prop] }

// hdrgmRequiredAttrs are the hdrgm properties libultrahdr's XMP reader treats as mandatory
// and will only look for as attributes on rdf:Description. Read out of libultrahdr v1.4.0
// lib/src/jpegrutils.cpp: its XMPXmlHandler collects attribute values only, and
// getMetadataFromXMP fails if any of these three is missing. The rest (GainMapMin, Gamma,
// OffsetSDR, OffsetHDR, HDRCapacityMin, BaseRenditionIsHDR) are optional there and default.
var hdrgmRequiredAttrs = []string{"Version", "GainMapMax", "HDRCapacityMax"}

// hdrgmValueProps are the per-channel-capable properties, the ones whose form actually
// varies between a luminance and an RGB gain map.
var hdrgmValueProps = []string{
	"GainMapMin", "GainMapMax", "Gamma", "OffsetSDR", "OffsetHDR",
}

// parseXMPGainMap reads the hdrgm properties out of an XMP packet.
//
// Namespace prefixes are resolved by encoding/xml for both elements and attributes, so a
// property is recognised by its namespace URI and local name whatever prefix the writer chose.
// A packet that will not parse yields a zero value and an error; a packet that parses but
// carries no hdrgm properties yields an empty, non-nil map set and no error, because "valid
// XMP with nothing of ours in it" is a different condition from "not XMP".
func parseXMPGainMap(packet []byte) (XMPGainMap, error) {
	x := XMPGainMap{Forms: map[string]PropForm{}, Values: map[string][]string{}}
	dec := xml.NewDecoder(bytes.NewReader(packet))
	// XMP packets in the wild carry entities and processing instructions; be permissive
	// about what we accept and strict only about what we conclude.
	dec.Strict = false

	// current names the hdrgm property element we are inside, if any, so that rdf:li text
	// can be attributed to it; inLi gates text collection so whitespace between elements
	// is not mistaken for a value.
	var current string
	var inLi bool
	var text strings.Builder

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return XMPGainMap{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			for _, a := range t.Attr {
				if a.Name.Space != hdrgmNS {
					continue
				}
				if a.Name.Local == "Version" {
					x.Version = a.Value
				}
				// An attribute never overrides an element already seen for the same
				// property: element form is the stricter fact about the file, and a
				// packet carrying both is readable by everything that reads either.
				if x.Forms[a.Name.Local] != PropElement {
					x.Forms[a.Name.Local] = PropAttribute
					x.Values[a.Name.Local] = []string{a.Value}
				}
			}
			switch {
			case t.Name.Space == hdrgmNS:
				current = t.Name.Local
				x.Forms[current] = PropElement
				x.Values[current] = nil
			case current != "" && t.Name.Local == "li":
				inLi = true
				text.Reset()
			}
		case xml.CharData:
			if inLi {
				text.Write(t)
			}
		case xml.EndElement:
			switch {
			case t.Name.Space == hdrgmNS && t.Name.Local == current:
				if current == "Version" && len(x.Values[current]) > 0 {
					x.Version = x.Values[current][0]
				}
				current = ""
			case inLi && t.Name.Local == "li":
				x.Values[current] = append(x.Values[current], strings.TrimSpace(text.String()))
				inLi = false
			}
		}
	}
	return x, nil
}

// containerItemNS is the GContainer item namespace, where a directory entry's Semantic lives.
const containerItemNS = "http://ns.google.com/photos/1.0/container/item/"

// hasGContainerGainMap reports whether an XMP packet declares a GContainer directory item
// with semantic "GainMap" — the declaration that makes the appended image a gain map rather
// than, say, a depth map or a thumbnail.
//
// Both spellings count: Item:Semantic="GainMap" as an attribute, and
// <Item:Semantic>GainMap</Item:Semantic> as an element. GContainer permits either, and the
// value is what carries the meaning.
func hasGContainerGainMap(packet []byte) bool {
	dec := xml.NewDecoder(bytes.NewReader(packet))
	dec.Strict = false
	inSemantic := false
	var text strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			for _, a := range t.Attr {
				if a.Name.Space == containerItemNS && a.Name.Local == "Semantic" &&
					a.Value == "GainMap" {
					return true
				}
			}
			if t.Name.Space == containerItemNS && t.Name.Local == "Semantic" {
				inSemantic = true
				text.Reset()
			}
		case xml.CharData:
			if inSemantic {
				text.Write(t)
			}
		case xml.EndElement:
			if inSemantic && t.Name.Space == containerItemNS && t.Name.Local == "Semantic" {
				if strings.TrimSpace(text.String()) == "GainMap" {
					return true
				}
				inSemantic = false
			}
			if t.Name.Local == "xmpmeta" {
				return false
			}
		}
	}
}
