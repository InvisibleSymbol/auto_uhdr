package icc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/invis/arw2uhdr/internal/color"
)

// ErrBadEXIF means the TIFF stream that should hold EXIF tags is not one, or its
// IFD structure does not hang together.
var ErrBadEXIF = errors.New("icc: malformed EXIF")

// EXIF tag numbers used here.
const (
	tagInteropIndex = 0x0001 // in the interoperability IFD: "R98" or "R03"
	tagExifIFD      = 0x8769 // pointer to the EXIF sub-IFD
	tagColorSpace   = 0xa001 // 1 = sRGB, 0xffff = uncalibrated
	tagInteropIFD   = 0xa005 // pointer to the interoperability sub-IFD
)

// EXIF ColorSpace values.
const (
	colorSpaceSRGB         = 1
	colorSpaceUncalibrated = 0xffff
)

// EXIFColor is the colour-space evidence a JPEG's EXIF block carries. It is thin
// by design, because EXIF itself is: the standard gives exactly one enumerated tag
// with two meaningful values, and everything else is convention.
type EXIFColor struct {
	// ColorSpace is EXIF tag 0xA001. 1 means sRGB; 0xFFFF means "uncalibrated",
	// which by universal convention means "not sRGB, look at InteropIndex".
	ColorSpace uint16
	// HasColorSpace distinguishes a missing tag from a tag holding zero.
	HasColorSpace bool
	// InteropIndex is tag 0x0001 of the interoperability IFD: "R98" for DCF
	// basic (sRGB), "R03" for DCF option (Adobe RGB), "THM" for a thumbnail file.
	InteropIndex string
}

// ParseEXIFColor reads the colour-space tags out of a TIFF byte stream — the
// payload of a JPEG's APP1 "Exif\0\0" segment, starting at the byte-order mark.
//
// Only the tags this package needs are extracted, and only from the IFDs that can
// contain them, so a corrupt or unusual maker note cannot affect the result.
func ParseEXIFColor(tiff []byte) (EXIFColor, error) {
	var out EXIFColor
	if len(tiff) < 8 {
		return out, fmt.Errorf("%w: %d bytes, need at least a TIFF header", ErrBadEXIF, len(tiff))
	}
	var bo binary.ByteOrder
	switch string(tiff[0:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return out, fmt.Errorf("%w: byte-order mark is %q, want \"II\" or \"MM\"", ErrBadEXIF, tiff[0:2])
	}
	if magic := bo.Uint16(tiff[2:4]); magic != 42 {
		return out, fmt.Errorf("%w: TIFF magic is %d, want 42", ErrBadEXIF, magic)
	}
	off := bo.Uint32(tiff[4:8])

	// Walk IFD0 for the EXIF sub-IFD pointer. Chained IFDs (IFD1 holds the
	// thumbnail) are not followed: a thumbnail's tags describe the thumbnail.
	entries, err := readIFD(tiff, bo, off)
	if err != nil {
		return out, err
	}
	exifOff, ok := pointerTag(entries, tiff, tagExifIFD)
	if !ok {
		return out, fmt.Errorf("%w: no EXIF sub-IFD (tag 0x%04x) in IFD0", ErrBadEXIF, tagExifIFD)
	}
	exifEntries, err := readIFD(tiff, bo, exifOff)
	if err != nil {
		return out, err
	}
	if e, ok := findTag(exifEntries, tagColorSpace); ok && e.typ == typeSHORT && e.count >= 1 {
		out.ColorSpace, out.HasColorSpace = readShort(bo, e), true
	}
	if interopOff, ok := pointerTag(exifEntries, tiff, tagInteropIFD); ok {
		if interopEntries, err := readIFD(tiff, bo, interopOff); err == nil {
			if e, ok := findTag(interopEntries, tagInteropIndex); ok {
				out.InteropIndex = strings.TrimRight(readASCII(tiff, bo, e), "\x00 ")
			}
		}
	}
	return out, nil
}

// ifdEntry is one 12-byte TIFF directory entry, kept in its raw form so the value
// field can be interpreted according to type and count.
type ifdEntry struct {
	tag         uint16
	typ         uint16
	count       uint32
	valueOffset uint32
}

// TIFF field types used here.
const (
	typeASCII = 2
	typeSHORT = 3
)

// readShort extracts a SHORT that is stored inline in the entry's 4-byte value
// field, which is where a single SHORT always lives.
//
// The subtlety is that the field was read as a uint32 in the file's byte order, so
// where the two significant bytes ended up depends on that order: in a big-endian
// file the value is the high half, in a little-endian file the low half. Reading
// the low half unconditionally gives 0 for every big-endian (MM) camera file.
func readShort(bo binary.ByteOrder, e ifdEntry) uint16 {
	if bo == binary.LittleEndian {
		return uint16(e.valueOffset)
	}
	return uint16(e.valueOffset >> 16)
}

// readIFD reads one image file directory's entries.
//
// The four-byte "next IFD" pointer that follows the entries is deliberately not
// read: the only chained directory in a JPEG is IFD1, which describes the embedded
// thumbnail, and a thumbnail's tags say nothing about the main image. Not reading it
// also means a file truncated right after the last entry — common — still parses.
func readIFD(b []byte, bo binary.ByteOrder, off uint32) ([]ifdEntry, error) {
	if uint64(off)+2 > uint64(len(b)) {
		return nil, fmt.Errorf("%w: IFD offset %d is past the %d-byte block", ErrBadEXIF, off, len(b))
	}
	n := uint32(bo.Uint16(b[off : off+2]))
	if end := uint64(off) + 2 + uint64(n)*12; end > uint64(len(b)) {
		return nil, fmt.Errorf("%w: IFD at %d declares %d entries, which do not fit in %d bytes",
			ErrBadEXIF, off, n, len(b))
	}
	es := make([]ifdEntry, 0, n)
	for i := range n {
		p := uint64(off) + 2 + uint64(i)*12
		es = append(es, ifdEntry{
			tag:         bo.Uint16(b[p : p+2]),
			typ:         bo.Uint16(b[p+2 : p+4]),
			count:       bo.Uint32(b[p+4 : p+8]),
			valueOffset: bo.Uint32(b[p+8 : p+12]),
		})
	}
	return es, nil
}

func findTag(es []ifdEntry, tag uint16) (ifdEntry, bool) {
	for _, e := range es {
		if e.tag == tag {
			return e, true
		}
	}
	return ifdEntry{}, false
}

// pointerTag reads a LONG-typed sub-IFD pointer, checking it lands inside the block.
// A LONG fills the value field exactly, so no byte-order fix-up is needed here.
func pointerTag(es []ifdEntry, b []byte, tag uint16) (uint32, bool) {
	e, ok := findTag(es, tag)
	if !ok || e.count < 1 {
		return 0, false
	}
	if uint64(e.valueOffset) >= uint64(len(b)) {
		return 0, false
	}
	return e.valueOffset, true
}

// readASCII returns an ASCII-typed entry's string. Values of four bytes or fewer
// are stored inline in the value field rather than at an offset, which is exactly
// the case for "R98\0" — get this wrong and the tag reads as garbage.
func readASCII(b []byte, bo binary.ByteOrder, e ifdEntry) string {
	if e.typ != typeASCII || e.count == 0 {
		return ""
	}
	if e.count <= 4 {
		var tmp [4]byte
		bo.PutUint32(tmp[:], e.valueOffset)
		return string(tmp[:e.count])
	}
	if uint64(e.valueOffset)+uint64(e.count) > uint64(len(b)) {
		return ""
	}
	return string(b[e.valueOffset : e.valueOffset+e.count])
}

// Identify turns EXIF's two-value colour-space vocabulary into an
// [Identification].
//
// EXIF can express exactly two colour spaces and does it through two tags that have
// to be read together. ColorSpace=1 means sRGB. ColorSpace=0xFFFF means
// "uncalibrated", which on its own means nothing at all; it is the DCF
// interoperability index that says which space, with "R98" for sRGB and "R03" for
// Adobe RGB. Cameras set the pair consistently, so agreement between them raises
// confidence and disagreement is worth reporting rather than resolving silently.
//
// The result is never better than [Named]: nothing here is measured, it is a
// two-byte declaration that the camera's menu setting was believed at capture time.
func (e EXIFColor) Identify() Identification {
	var ev []string
	if e.HasColorSpace {
		ev = append(ev, fmt.Sprintf("EXIF ColorSpace=%d (%s)", e.ColorSpace, colorSpaceName(e.ColorSpace)))
	} else {
		ev = append(ev, "no EXIF ColorSpace tag")
	}
	if e.InteropIndex != "" {
		ev = append(ev, fmt.Sprintf("InteropIndex=%q (%s)", e.InteropIndex, interopName(e.InteropIndex)))
	}

	fromCS, hasCS := color.Unknown, false
	if e.HasColorSpace {
		switch e.ColorSpace {
		case colorSpaceSRGB:
			fromCS, hasCS = color.SRGB, true
		case colorSpaceUncalibrated:
			// Deliberately no default: "uncalibrated" is a statement that the
			// tag cannot answer, and the interop index has to.
		default:
			ev = append(ev, fmt.Sprintf("EXIF ColorSpace value %d is not defined by the specification", e.ColorSpace))
		}
	}
	fromII, hasII := color.Unknown, false
	switch strings.ToUpper(e.InteropIndex) {
	case "R98":
		fromII, hasII = color.SRGB, true
	case "R03":
		fromII, hasII = color.AdobeRGB, true
	}

	switch {
	case hasCS && hasII && fromCS == fromII:
		ev = append(ev, "ColorSpace and InteropIndex agree")
		return named(fromCS, ev)
	case hasCS && hasII:
		// R03 with ColorSpace=1 happens on cameras whose menu was switched to
		// Adobe RGB but whose firmware still writes the sRGB tag. The interop
		// index is the more specific claim, so prefer it and say so.
		ev = append(ev, fmt.Sprintf("ColorSpace says %s but InteropIndex says %s; trusting the more specific InteropIndex", fromCS, fromII))
		return named(fromII, ev)
	case hasII:
		return named(fromII, ev)
	case hasCS:
		return named(fromCS, ev)
	case e.HasColorSpace && e.ColorSpace == colorSpaceUncalibrated:
		ev = append(ev, "ColorSpace is \"uncalibrated\" and there is no InteropIndex to disambiguate it")
		return unknownID(ev...)
	}
	return unknownID(ev...)
}

func named(s color.Space, ev []string) Identification {
	return Identification{
		Space:       s,
		Confidence:  Named,
		Evidence:    ev,
		ChromaDelta: math.NaN(),
		CurveDelta:  math.NaN(),
	}
}

func colorSpaceName(v uint16) string {
	switch v {
	case colorSpaceSRGB:
		return "sRGB"
	case colorSpaceUncalibrated:
		return "uncalibrated"
	}
	return "undefined"
}

func interopName(s string) string {
	switch strings.ToUpper(s) {
	case "R98":
		return "DCF basic file, sRGB"
	case "R03":
		return "DCF option file, Adobe RGB"
	case "THM":
		return "DCF thumbnail file"
	}
	return "unrecognised"
}
