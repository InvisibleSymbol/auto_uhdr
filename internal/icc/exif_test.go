package icc

import (
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/invis/arw2uhdr/internal/color"
)

// The real thing: a Sony RX100M7 EXIF block, maker note and thumbnail included,
// carved out of one of the project's own sample photographs. exiftool reports
// "ColorSpace: 1 (sRGB)" and "InteropIndex: R98 - DCF basic file (sRGB)" for this
// file; those are the two values this must recover.
func TestParseRealCameraEXIF(t *testing.T) {
	jpg := readFixture(t, "sony_exif_srgb.jpg")
	tiff := ExtractEXIF(jpg)
	if tiff == nil {
		t.Fatal("no EXIF block found")
	}
	if string(tiff[0:2]) != "II" {
		t.Errorf("byte order = %q, want little-endian \"II\" for a Sony file", tiff[0:2])
	}
	ec, err := ParseEXIFColor(tiff)
	if err != nil {
		t.Fatalf("ParseEXIFColor: %v", err)
	}
	if !ec.HasColorSpace || ec.ColorSpace != 1 {
		t.Errorf("ColorSpace = %d (present %v), want 1 as exiftool reports", ec.ColorSpace, ec.HasColorSpace)
	}
	if ec.InteropIndex != "R98" {
		t.Errorf("InteropIndex = %q, want %q as exiftool reports", ec.InteropIndex, "R98")
	}
	id := ec.Identify()
	if id.Space != color.SRGB || id.Confidence != Named {
		t.Errorf("identified as %v (%v), want sRGB at named confidence", id.Space, id.Confidence)
	}
	t.Logf("%s", id)
}

// EXIF's colour vocabulary is two tags with four meaningful combinations. All of
// them, including the two that disagree, have to produce a defensible answer.
func TestEXIFColorIdentification(t *testing.T) {
	for _, c := range []struct {
		name       string
		in         EXIFColor
		want       color.Space
		confidence Confidence
		evidence   string
	}{
		{"sRGB, DCF basic", EXIFColor{ColorSpace: 1, HasColorSpace: true, InteropIndex: "R98"}, color.SRGB, Named, "agree"},
		{"uncalibrated, DCF option", EXIFColor{ColorSpace: 0xffff, HasColorSpace: true, InteropIndex: "R03"}, color.AdobeRGB, Named, "R03"},
		{"sRGB, no interop", EXIFColor{ColorSpace: 1, HasColorSpace: true}, color.SRGB, Named, "ColorSpace=1"},
		{"interop only", EXIFColor{InteropIndex: "R03"}, color.AdobeRGB, Named, "R03"},
		{"sRGB tag with R03 interop", EXIFColor{ColorSpace: 1, HasColorSpace: true, InteropIndex: "R03"}, color.AdobeRGB, Named, "more specific"},
		{"uncalibrated alone", EXIFColor{ColorSpace: 0xffff, HasColorSpace: true}, color.Unknown, None, "uncalibrated"},
		{"nothing at all", EXIFColor{}, color.Unknown, None, "no EXIF ColorSpace"},
		{"undefined value", EXIFColor{ColorSpace: 7, HasColorSpace: true}, color.Unknown, None, "not defined"},
		{"thumbnail interop", EXIFColor{ColorSpace: 0xffff, HasColorSpace: true, InteropIndex: "THM"}, color.Unknown, None, "THM"},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := c.in.Identify()
			if id.Space != c.want {
				t.Errorf("space = %v, want %v\n%s", id.Space, c.want, id)
			}
			if id.Confidence != c.confidence {
				t.Errorf("confidence = %v, want %v\n%s", id.Confidence, c.confidence, id)
			}
			if !strings.Contains(id.String(), c.evidence) {
				t.Errorf("evidence does not mention %q: %s", c.evidence, id)
			}
		})
	}
}

// A big-endian ("MM") EXIF block stores an inline SHORT in the high half of the
// value field. Reading the low half unconditionally returns 0 for every such file,
// which is the whole camera population that writes MM.
func TestEXIFHandlesBothByteOrders(t *testing.T) {
	for _, bo := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		tiff := buildEXIF(bo, 0xffff, "R03")
		ec, err := ParseEXIFColor(tiff)
		if err != nil {
			t.Fatalf("%v: %v", bo, err)
		}
		if !ec.HasColorSpace || ec.ColorSpace != 0xffff {
			t.Errorf("%v: ColorSpace = %d, want 65535", bo, ec.ColorSpace)
		}
		if ec.InteropIndex != "R03" {
			t.Errorf("%v: InteropIndex = %q, want R03", bo, ec.InteropIndex)
		}
		if id := ec.Identify(); id.Space != color.AdobeRGB {
			t.Errorf("%v: identified as %v, want Adobe RGB", bo, id.Space)
		}
	}
}

func TestParseEXIFColorRejectsGarbage(t *testing.T) {
	good := buildEXIF(binary.LittleEndian, 1, "R98")
	for name, in := range map[string][]byte{
		"empty":          nil,
		"short":          good[:6],
		"bad byte order": append([]byte("XX"), good[2:]...),
		"bad magic": func() []byte {
			b := append([]byte(nil), good...)
			binary.LittleEndian.PutUint16(b[2:4], 43)
			return b
		}(),
		"ifd0 offset past end": func() []byte {
			b := append([]byte(nil), good...)
			binary.LittleEndian.PutUint32(b[4:8], 1<<20)
			return b
		}(),
		"absurd entry count": func() []byte {
			b := append([]byte(nil), good...)
			binary.LittleEndian.PutUint16(b[8:10], 4000)
			return b
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseEXIFColor(in); !errors.Is(err, ErrBadEXIF) {
				t.Errorf("ParseEXIFColor = %v, want an ErrBadEXIF", err)
			}
		})
	}
	// Truncating a real EXIF block anywhere must error, never panic.
	camera := ExtractEXIF(readFixture(t, "sony_exif_srgb.jpg"))
	for n := 0; n < len(camera); n += 251 {
		_, _ = ParseEXIFColor(camera[:n])
	}
}

// buildEXIF writes a minimal but structurally real TIFF stream: IFD0 with an
// ExifIFD pointer, the EXIF IFD with ColorSpace and an InteropIFD pointer, and the
// interoperability IFD with its index string.
func buildEXIF(bo binary.ByteOrder, colorSpace uint16, interop string) []byte {
	// Fixed layout, so the offsets can be written directly.
	const (
		ifd0Off    = 8
		exifOff    = ifd0Off + 2 + 12 + 4 // 26
		interopOff = exifOff + 2 + 24 + 4 // 56
		end        = interopOff + 2 + 12 + 4
	)
	b := make([]byte, end)
	if bo == binary.BigEndian {
		copy(b[0:2], "MM")
	} else {
		copy(b[0:2], "II")
	}
	bo.PutUint16(b[2:4], 42)
	bo.PutUint32(b[4:8], ifd0Off)

	putEntry := func(off int, tag, typ uint16, count, value uint32) {
		bo.PutUint16(b[off:], tag)
		bo.PutUint16(b[off+2:], typ)
		bo.PutUint32(b[off+4:], count)
		bo.PutUint32(b[off+8:], value)
	}
	// A SHORT stored inline occupies the first two bytes of the value field,
	// which is the high half when read back as a big-endian uint32.
	shortValue := func(v uint16) uint32 {
		if bo == binary.BigEndian {
			return uint32(v) << 16
		}
		return uint32(v)
	}
	// ASCII of four bytes or fewer is stored inline too.
	asciiValue := func(s string) uint32 {
		var tmp [4]byte
		copy(tmp[:], s)
		return bo.Uint32(tmp[:])
	}

	bo.PutUint16(b[ifd0Off:], 1)
	putEntry(ifd0Off+2, tagExifIFD, 4, 1, exifOff)

	bo.PutUint16(b[exifOff:], 2)
	putEntry(exifOff+2, tagColorSpace, typeSHORT, 1, shortValue(colorSpace))
	putEntry(exifOff+14, tagInteropIFD, 4, 1, interopOff)

	bo.PutUint16(b[interopOff:], 1)
	putEntry(interopOff+2, tagInteropIndex, typeASCII, uint32(len(interop)+1), asciiValue(interop))
	return b
}
