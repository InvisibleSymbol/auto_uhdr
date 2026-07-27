package icc

import (
	"crypto/md5"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/invis/arw2uhdr/internal/color"
)

// Errors reported by [Parse] and the JPEG helpers. All of them are wrapped with
// context, so test with errors.Is rather than comparing.
var (
	// ErrNotProfile means the bytes are not an ICC profile at all: too short to
	// hold a header, or missing the 'acsp' signature at offset 36.
	ErrNotProfile = errors.New("icc: not an ICC profile")
	// ErrMalformed means the header parsed but the structure inside it does not
	// hang together — a tag pointing past the end of the buffer, an absurd tag
	// count, a tag whose type-specific body is truncated.
	ErrMalformed = errors.New("icc: malformed profile")
	// ErrNoProfile means the container (a JPEG) carried no embedded profile. It
	// is an expected outcome, not a failure: most camera JPEGs have none.
	ErrNoProfile = errors.New("icc: no embedded profile")
)

const (
	headerSize = 128
	// signature 'acsp' at offset 36 is the only real magic an ICC profile has.
	acspOffset = 36
	// maxTagCount bounds the tag table before any allocation. The largest real
	// profiles carry a few dozen tags; anything past this is a corrupt length
	// field being read as a count.
	maxTagCount = 1024
)

// Version is an ICC profile version, unpacked from the header's BCD encoding.
type Version struct{ Major, Minor, Patch uint8 }

// String renders the version the way the specification and every tool spell it.
func (v Version) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }

// Header is the fixed 128-byte ICC profile header, decoded.
//
// The four-character signature fields (CMMType, Class, DataSpace, PCS, Platform,
// Manufacturer, Model, Creator) are kept as the strings they are in the file,
// trailing spaces and all, because that is how the specification tabulates them
// ("RGB " is a four-byte signature, not a three-letter word) and stripping them
// would make 'RGB ' and a hypothetical 'RGB\0' indistinguishable.
type Header struct {
	Size            uint32    // declared byte length of the whole profile
	CMMType         string    // preferred CMM, e.g. "lcms", often empty
	Version         Version   // 2.x or 4.x in practice
	Class           string    // "mntr" display, "scnr" input, "prtr" output, "spac" colour space
	DataSpace       string    // "RGB ", "GRAY", "CMYK", ...
	PCS             string    // "XYZ " or "Lab "
	Created         time.Time // zero if the file's date field is all zeros
	Platform        string    // "APPL", "MSFT", ...
	Flags           uint32
	Manufacturer    string
	Model           string
	Attributes      uint64
	RenderingIntent uint32
	Illuminant      color.XYZ // the PCS illuminant; D50 in every conforming profile
	Creator         string
	ID              [16]byte // MD5 profile ID, all zero when the writer did not compute one
}

// IsRGBMatrix reports whether the profile is the shape this package can actually
// interpret: an RGB device or colour-space profile connecting through XYZ. A "Lab "
// PCS or a CMYK data space means the colour transform lives in lookup tables that
// this package does not evaluate.
func (h Header) IsRGBMatrix() bool { return h.DataSpace == "RGB " && h.PCS == "XYZ " }

// Tag is one entry in the profile's tag directory.
type Tag struct {
	Sig    string // four-character tag signature, e.g. "rXYZ"
	Offset uint32 // byte offset into the profile
	Size   uint32 // byte length
	Type   string // four-character type signature read from the tag's first word
}

// Profile is a parsed ICC profile: its header, its tag directory, and the original
// bytes. Tag payloads are not copied — [Profile.TagData] returns sub-slices of Raw —
// so a Profile is cheap to hold and must not be mutated through Raw.
type Profile struct {
	Header Header
	Tags   []Tag
	Raw    []byte
}

// Parse decodes an ICC profile. It validates the header signature, then walks the
// tag directory, checking every offset and length against the buffer before
// recording it, so no later accessor can read out of bounds.
//
// The declared profile size in the header is checked against the buffer but a
// buffer *longer* than the declaration is accepted and truncated to it: JPEG APP2
// reassembly and some writers pad, and rejecting an otherwise valid profile over
// trailing padding would fail on real files for no benefit.
func Parse(b []byte) (*Profile, error) {
	if len(b) < headerSize {
		return nil, fmt.Errorf("%w: %d bytes, need at least %d", ErrNotProfile, len(b), headerSize)
	}
	if sig := string(b[acspOffset : acspOffset+4]); sig != "acsp" {
		return nil, fmt.Errorf("%w: signature at offset %d is %q, want \"acsp\"", ErrNotProfile, acspOffset, sig)
	}
	size := binary.BigEndian.Uint32(b[0:4])
	switch {
	case size < headerSize+4:
		return nil, fmt.Errorf("%w: declared size %d is smaller than a header", ErrMalformed, size)
	case int(size) > len(b):
		return nil, fmt.Errorf("%w: declares %d bytes, buffer has %d", ErrMalformed, size, len(b))
	}
	b = b[:size]

	p := &Profile{Raw: b, Header: parseHeader(b)}

	n := binary.BigEndian.Uint32(b[headerSize : headerSize+4])
	if n > maxTagCount {
		return nil, fmt.Errorf("%w: tag count %d exceeds the %d this package will allocate for", ErrMalformed, n, maxTagCount)
	}
	end := headerSize + 4 + int(n)*12
	if end > len(b) {
		return nil, fmt.Errorf("%w: tag table of %d entries needs %d bytes, profile has %d", ErrMalformed, n, end, len(b))
	}
	p.Tags = make([]Tag, 0, n)
	for i := range int(n) {
		off := headerSize + 4 + i*12
		t := Tag{
			Sig:    string(b[off : off+4]),
			Offset: binary.BigEndian.Uint32(b[off+4 : off+8]),
			Size:   binary.BigEndian.Uint32(b[off+8 : off+12]),
		}
		hi := uint64(t.Offset) + uint64(t.Size)
		if hi > uint64(len(b)) {
			return nil, fmt.Errorf("%w: tag %q spans [%d,%d) but the profile is %d bytes",
				ErrMalformed, t.Sig, t.Offset, hi, len(b))
		}
		if t.Size >= 4 {
			t.Type = string(b[t.Offset : t.Offset+4])
		}
		p.Tags = append(p.Tags, t)
	}
	return p, nil
}

func parseHeader(b []byte) Header {
	be := binary.BigEndian
	h := Header{
		Size:            be.Uint32(b[0:4]),
		CMMType:         string(b[4:8]),
		Class:           string(b[12:16]),
		DataSpace:       string(b[16:20]),
		PCS:             string(b[20:24]),
		Created:         parseDateTime(b[24:36]),
		Platform:        string(b[40:44]),
		Flags:           be.Uint32(b[44:48]),
		Manufacturer:    string(b[48:52]),
		Model:           string(b[52:56]),
		Attributes:      be.Uint64(b[56:64]),
		RenderingIntent: be.Uint32(b[64:68]),
		Illuminant:      readXYZNumber(b[68:80]),
		Creator:         string(b[80:84]),
	}
	// Version is BCD: 0x02100000 is 2.1.0. The nibbles of byte 9 are the minor
	// and bugfix numbers; bytes 10 and 11 are reserved.
	h.Version = Version{Major: b[8], Minor: b[9] >> 4, Patch: b[9] & 0x0f}
	copy(h.ID[:], b[84:100])
	// A CMMType of four NULs is "no preference"; report it as empty rather than
	// as four control characters.
	if strings.Trim(h.CMMType, "\x00") == "" {
		h.CMMType = ""
	}
	if strings.Trim(h.Creator, "\x00") == "" {
		h.Creator = ""
	}
	return h
}

// parseDateTime reads the ICC dateTimeNumber: six big-endian uint16 fields, UTC.
// An all-zero date (common; writers that do not care) becomes the zero Time.
func parseDateTime(b []byte) time.Time {
	be := binary.BigEndian
	y, mo, d := be.Uint16(b[0:2]), be.Uint16(b[2:4]), be.Uint16(b[4:6])
	hh, mm, ss := be.Uint16(b[6:8]), be.Uint16(b[8:10]), be.Uint16(b[10:12])
	if y == 0 && mo == 0 && d == 0 && hh == 0 && mm == 0 && ss == 0 {
		return time.Time{}
	}
	// Out-of-range components are normalised by time.Date rather than rejected;
	// a nonsense date is not a reason to refuse to read a profile's colorants.
	return time.Date(int(y), time.Month(mo), int(d), int(hh), int(mm), int(ss), 0, time.UTC)
}

// s15Fixed16 decodes ICC's s15Fixed16Number: a signed 32-bit value with 16
// fractional bits, so 0x00010000 is exactly 1.0.
func s15Fixed16(v uint32) float64 { return float64(int32(v)) / 65536 }

// toS15Fixed16 is the inverse of [s15Fixed16], rounding to nearest.
func toS15Fixed16(v float64) uint32 {
	x := v * 65536
	if x >= 0 {
		x += 0.5
	} else {
		x -= 0.5
	}
	// Saturate rather than wrap: a value outside s15Fixed16's range is a bug in
	// the caller, but wrapping would turn a bright colorant into a negative one.
	const lo, hi = -32768 * 65536.0, 32767.99998 * 65536.0
	if x < lo {
		x = lo
	}
	if x > hi {
		x = hi
	}
	return uint32(int32(x))
}

// readXYZNumber decodes an XYZNumber: three consecutive s15Fixed16 values.
func readXYZNumber(b []byte) color.XYZ {
	be := binary.BigEndian
	return color.XYZ{
		X: s15Fixed16(be.Uint32(b[0:4])),
		Y: s15Fixed16(be.Uint32(b[4:8])),
		Z: s15Fixed16(be.Uint32(b[8:12])),
	}
}

// TagData returns the raw bytes of the named tag, including its four-byte type
// signature, as a sub-slice of Raw. The second result is false if the tag is absent.
//
// Note that several tags may legally share one byte range: writers routinely point
// rTRC, gTRC and bTRC at a single curve. Callers must therefore not assume the
// returned slices are disjoint, and must not write through them.
func (p *Profile) TagData(sig string) ([]byte, bool) {
	if p == nil {
		return nil, false
	}
	for _, t := range p.Tags {
		if t.Sig == sig {
			return p.Raw[t.Offset : t.Offset+t.Size], true
		}
	}
	return nil, false
}

// HasTag reports whether the tag directory contains sig.
func (p *Profile) HasTag(sig string) bool {
	_, ok := p.TagData(sig)
	return ok
}

// TagSigs returns the tag signatures in directory order, which is useful in error
// messages and tests and is how a profile is usually summarised by tooling.
func (p *Profile) TagSigs() []string {
	if p == nil {
		return nil
	}
	out := make([]string, len(p.Tags))
	for i, t := range p.Tags {
		out[i] = t.Sig
	}
	return out
}

// Description returns the profile's human-readable name from the 'desc' tag, or ""
// if absent or unreadable. Both the v2 textDescriptionType and the v4 mluc
// encodings are handled.
func (p *Profile) Description() string { return p.textTag("desc") }

// Copyright returns the 'cprt' tag's text, or "" if absent.
func (p *Profile) Copyright() string { return p.textTag("cprt") }

func (p *Profile) textTag(sig string) string {
	b, ok := p.TagData(sig)
	if !ok || len(b) < 8 {
		return ""
	}
	switch string(b[0:4]) {
	case "desc": // textDescriptionType (v2)
		return parseTextDescription(b)
	case "mluc": // multiLocalizedUnicodeType (v4)
		return parseMLUC(b)
	case "text": // textType (v2 cprt)
		return trimNul(string(b[8:]))
	case "utf8": // utf8Type
		return trimNul(string(b[8:]))
	}
	return ""
}

// parseTextDescription reads ICC v2 textDescriptionType: after the 8-byte type
// header comes a uint32 ASCII length and that many bytes of NUL-terminated ASCII,
// then Unicode and ScriptCode variants this package ignores. The ASCII field is
// the one every writer fills in.
func parseTextDescription(b []byte) string {
	if len(b) < 12 {
		return ""
	}
	n := binary.BigEndian.Uint32(b[8:12])
	if n == 0 || uint64(12)+uint64(n) > uint64(len(b)) {
		return ""
	}
	return trimNul(string(b[12 : 12+n]))
}

// parseMLUC reads ICC v4 multiLocalizedUnicodeType and returns the first record's
// string, preferring an en-US one if present. Strings are UTF-16BE.
func parseMLUC(b []byte) string {
	if len(b) < 16 {
		return ""
	}
	be := binary.BigEndian
	n := be.Uint32(b[8:12])
	recSize := be.Uint32(b[12:16])
	if n == 0 || recSize < 12 {
		return ""
	}
	best := ""
	for i := range int(n) {
		off := 16 + i*int(recSize)
		if off+12 > len(b) {
			break
		}
		lang := string(b[off : off+2])
		ctry := string(b[off+2 : off+4])
		length := be.Uint32(b[off+4 : off+8])
		start := be.Uint32(b[off+8 : off+12])
		hi := uint64(start) + uint64(length)
		if hi > uint64(len(b)) || length%2 != 0 {
			continue
		}
		s := decodeUTF16BE(b[start:hi])
		if s == "" {
			continue
		}
		if lang == "en" && ctry == "US" {
			return s
		}
		if best == "" {
			best = s
		}
	}
	return best
}

func decodeUTF16BE(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.BigEndian.Uint16(b[i*2:])
	}
	return trimNul(string(utf16.Decode(u)))
}

func trimNul(s string) string { return strings.TrimRight(s, "\x00") }

// WhitePoint returns the media white point from the 'wtpt' tag.
//
// Be aware of what this value is in a conforming profile: for a display profile the
// PCS is D50-relative, so wtpt holds D50 and the *actual* display white is recorded
// implicitly by the 'chad' matrix. [Profile.Primaries] undoes that; this accessor
// deliberately does not, so a caller inspecting a file sees what the file says.
func (p *Profile) WhitePoint() (color.XYZ, bool) {
	b, ok := p.TagData("wtpt")
	if !ok || len(b) < 20 || string(b[0:4]) != "XYZ " {
		return color.XYZ{}, false
	}
	return readXYZNumber(b[8:20]), true
}

// Colorants returns the rXYZ, gXYZ and bXYZ tags exactly as stored: the columns of
// the profile's RGB-to-PCS matrix, which is to say the primaries already adapted to
// D50. Use [Profile.Primaries] for chromaticities comparable with a [color.Space].
func (p *Profile) Colorants() (r, g, b color.XYZ, ok bool) {
	r, ok1 := p.xyzTag("rXYZ")
	g, ok2 := p.xyzTag("gXYZ")
	b, ok3 := p.xyzTag("bXYZ")
	return r, g, b, ok1 && ok2 && ok3
}

func (p *Profile) xyzTag(sig string) (color.XYZ, bool) {
	b, ok := p.TagData(sig)
	if !ok || len(b) < 20 || string(b[0:4]) != "XYZ " {
		return color.XYZ{}, false
	}
	return readXYZNumber(b[8:20]), true
}

// ChromaticAdaptation returns the 'chad' tag: the 3x3 matrix the profile's writer
// used to adapt the device's real white point to the D50 PCS. It is stored as an
// s15Fixed16Array of nine values in row-major order.
func (p *Profile) ChromaticAdaptation() (color.Matrix3, bool) {
	b, ok := p.TagData("chad")
	if !ok || len(b) < 8+9*4 || string(b[0:4]) != "sf32" {
		return color.Identity3, false
	}
	var m color.Matrix3
	for i := range 9 {
		v := s15Fixed16(binary.BigEndian.Uint32(b[8+i*4 : 12+i*4]))
		m[i/3][i%3] = v
	}
	return m, true
}

// Primaries reconstructs the device's own RGB primaries and white point in the
// chromaticity terms a [color.Primaries] uses, so a profile can be compared with a
// known colour space.
//
// This is not a straight read of the colorant tags. Those are D50-adapted: the
// profile stores what the device's red looks like *after* the writer transported it
// to the D50 profile connection space, and wtpt holds D50 rather than the display's
// actual white. Comparing either against Display P3's published chromaticities
// would put every D65 space in the wrong place — sRGB's red would come back at
// x=0.6484 instead of 0.6400.
//
// So the profile's own 'chad' matrix is inverted and applied to the colorants and
// to the white point, which exactly undoes what the writer did. Using the profile's
// matrix rather than recomputing a Bradford adaptation here matters: a writer that
// used von Kries, or plain XYZ scaling, or a slightly different cone-response
// matrix, still round-trips exactly, because the file records the transform it
// actually performed.
//
// Where 'chad' is absent no adaptation is undone, and the colorant and white-point
// tags are read at face value. That is the correct reading for the older v2
// profiles that store the media white point directly rather than D50.
func (p *Profile) Primaries() (color.Primaries, bool) {
	r, g, b, ok := p.Colorants()
	if !ok {
		return color.Primaries{}, false
	}
	white, ok := p.WhitePoint()
	if !ok {
		white = color.D50
	}
	if chad, has := p.ChromaticAdaptation(); has {
		inv, invertible := chad.Inverse()
		if !invertible {
			return color.Primaries{}, false
		}
		r, g, b = inv.ApplyXYZ(r), inv.ApplyXYZ(g), inv.ApplyXYZ(b)
		white = inv.ApplyXYZ(white)
	}
	prim := color.Primaries{
		R:     r.Chromaticity(),
		G:     g.Chromaticity(),
		B:     b.Chromaticity(),
		White: white.Chromaticity(),
	}
	if !primariesUsable(prim) {
		return color.Primaries{}, false
	}
	return prim, true
}

// primariesUsable rejects degenerate reconstructions — a zeroed colorant, a NaN
// from a division by a zero sum — so callers get a clean "unknown" instead of a
// chromaticity distance of NaN that compares false against everything.
func primariesUsable(p color.Primaries) bool {
	for _, c := range []color.Chromaticity{p.R, p.G, p.B, p.White} {
		if c.X != c.X || c.Y != c.Y { // NaN
			return false
		}
		if c.X == 0 && c.Y == 0 {
			return false
		}
	}
	return true
}

// ComputeID returns the MD5 profile ID for the given profile bytes, computed the
// way the ICC specification defines it: over the whole profile with the flags
// (bytes 44-47), rendering intent (64-67) and profile ID (84-99) fields set to
// zero, since those may be rewritten by an embedder without changing the colour
// transform.
func ComputeID(b []byte) ([16]byte, error) {
	if len(b) < headerSize {
		return [16]byte{}, fmt.Errorf("%w: %d bytes", ErrNotProfile, len(b))
	}
	tmp := make([]byte, len(b))
	copy(tmp, b)
	for _, r := range [][2]int{{44, 48}, {64, 68}, {84, 100}} {
		clear(tmp[r[0]:r[1]])
	}
	return md5.Sum(tmp), nil
}

// CheckID recomputes the profile ID and compares it to the one in the header.
// It returns false with no error when the header's ID is all zeros, which is legal
// and common: it means the writer declined to compute one, not that it is wrong.
func (p *Profile) CheckID() (ok bool, present bool) {
	if p == nil {
		return false, false
	}
	if p.Header.ID == ([16]byte{}) {
		return false, false
	}
	got, err := ComputeID(p.Raw)
	if err != nil {
		return false, true
	}
	return got == p.Header.ID, true
}

// String summarises a profile in one line, for logs and test failure messages.
func (p *Profile) String() string {
	if p == nil {
		return "<nil profile>"
	}
	h := p.Header
	desc := p.Description()
	if desc == "" {
		desc = "(no description)"
	}
	return fmt.Sprintf("ICC v%s %s/%s %q, %d bytes, %d tags",
		h.Version, h.Class, strings.TrimSpace(h.DataSpace), desc, h.Size, len(p.Tags))
}
