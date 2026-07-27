// Package ultrahdr assembles an Ultra HDR (JPEG_R) file: a base SDR JPEG with a GContainer +
// hdrgm XMP and an MPF index, followed by an appended gain-map JPEG carrying its hdrgm metadata.
//
// This is a pure-Go implementation of the Android Ultra HDR v1.1 / Adobe hdrgm (XMP) variant.
// The package boundary matches a future libultrahdr cgo backend: Encode(baseJPEG, gm, meta, opts).
//
// # Two parser families read hdrgm XMP, and they do not agree
//
// The hdrgm schema lets a gain-map property be written two ways: as an attribute on
// rdf:Description (hdrgm:GainMapMax="1.5") or as a child element wrapping an rdf:Seq
// (<hdrgm:GainMapMax><rdf:Seq><rdf:li>1.5</rdf:li>...). Only the element form can carry three
// per-channel values, so a per-channel (RGB) gain map has no choice but to use it. The two
// major readers split on exactly that point:
//
//   - Skia — Chrome, and Android's ImageDecoder — reads both. src/codec/SkXmp.cpp:196-269,
//     get_attr_float3_as_list, takes an rdf:Seq of three and falls back to a scalar attribute.
//   - libultrahdr reads only the attribute form. Its XMPXmlHandler (lib/src/jpegrutils.cpp)
//     accumulates attribute values as the parser walks the packet and never looks at element
//     content, so an element-only packet fails with "could not find attribute hdrgm:GainMapMax".
//
// So an RGB gain map written as hdrgm XMP alone opens in Chrome and on Android and is rejected
// by everything built on libultrahdr, with no indication in the file that anything is wrong.
//
// Two things follow, and this package does both. It writes an ISO 21496-1 gain-map metadata
// segment alongside the XMP (see [Options.NoISO21496]): libultrahdr v1.4.0 and later read that
// block in preference to the XMP, so carrying it makes a per-channel map readable by both
// families at once. And it reports the situation rather than leaving it to be discovered —
// [VerifyReport] returns a [Compatibility] saying which families accept a given file, with
// the operator-facing text in [WarnElementOnlyXMP] and its neighbours.
package ultrahdr

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/jpeg"

	"github.com/invis/arw2uhdr/internal/gainmap"
)

// Options controls encoding.
type Options struct {
	GainMapQuality int // JPEG quality for the gain map (default 90)

	// NoISO21496 suppresses the ISO 21496-1 gain-map metadata APP2 segment, which is
	// otherwise written alongside — never instead of — the hdrgm XMP. It is a negative
	// flag so that the zero value writes the segment, matching [DefaultOptions].
	//
	// Leave it off unless a specific reader is choking on the segment. libultrahdr reads
	// the ISO block in preference to the XMP one, and its XMP reader cannot see the
	// element-form properties a per-channel gain map needs, so for an RGB map this segment
	// is the difference between libultrahdr reading the file and rejecting it. See
	// [Compatibility] and the notes in iso21496.go.
	NoISO21496 bool

	// ICCProfile is an ICC profile to attach to the base image, as raw profile bytes
	// (the contents of a .icc file, not a JPEG segment).
	//
	// It is only used when the base JPEG carries no profile of its own; a base that
	// already has one is left untouched, because its embedded profile describes the pixels
	// that are actually there and a caller-supplied one is at best a guess about them.
	// Nil means "attach nothing", which leaves an untagged base untagged — readers then
	// assume sRGB, which is what a camera JPEG almost always is.
	ICCProfile []byte
}

// DefaultOptions returns spec-reasonable defaults.
func DefaultOptions() Options { return Options{GainMapQuality: 90} }

// Encode produces the Ultra HDR file bytes from a base SDR JPEG and a computed gain map.
func Encode(baseJPEG []byte, gm *gainmap.GainMap, meta gainmap.Metadata, o Options) ([]byte, error) {
	if o.GainMapQuality <= 0 {
		o.GainMapQuality = 90
	}
	if len(baseJPEG) < 2 || baseJPEG[0] != 0xFF || baseJPEG[1] != 0xD8 {
		return nil, errors.New("ultrahdr: base is not a JPEG")
	}

	// 1) encode the gain map as a JPEG and splice in its hdrgm XMP.
	gmRaw, err := encodeGainMapJPEG(gm, o.GainMapQuality)
	if err != nil {
		return nil, fmt.Errorf("gainmap jpeg: %w", err)
	}
	// The gain map carries the metadata twice: hdrgm XMP, which Skia/Chrome/Android read,
	// and the ISO 21496-1 binary block, which libultrahdr prefers and which is the only one
	// of the two that can express a per-channel map to it. See [Compatibility].
	gmSegs := [][]byte{app1XMP(gainmapHdrgmXMP(meta))}
	if !o.NoISO21496 {
		iso, err := isoGainMapSegment(meta)
		if err != nil {
			return nil, err
		}
		gmSegs = append(gmSegs, iso)
	}
	gmFinal, _, err := insertSegments(gmRaw, gmSegs)
	if err != nil {
		return nil, fmt.Errorf("gainmap splice: %w", err)
	}

	// 2) build the primary's GContainer XMP (needs the final gain-map length) and MPF index.
	primXMP := app1XMP(primaryGContainerXMP(len(gmFinal)))
	mpf, f := buildMPF()

	// 3) splice into the base JPEG in libultrahdr's order — XMP, ICC, ISO, MPF — and
	//    remember where the MPF landed so its offsets can be patched.
	primSegs := [][]byte{primXMP}
	if len(o.ICCProfile) > 0 && !hasICCProfile(baseJPEG) {
		icc, err := iccSegments(o.ICCProfile)
		if err != nil {
			return nil, err
		}
		primSegs = append(primSegs, icc...)
	}
	if !o.NoISO21496 {
		primSegs = append(primSegs, isoPrimarySegment())
	}
	mpfIdx := len(primSegs)
	primSegs = append(primSegs, mpf)

	primary, insAbs, err := insertSegments(baseJPEG, primSegs)
	if err != nil {
		return nil, fmt.Errorf("base splice: %w", err)
	}
	mpfAbs := insAbs[mpfIdx]

	// 4) patch the MPF offsets/sizes now that lengths are known.
	primaryLen := len(primary)
	endianAbs := mpfAbs + f.endianOff
	putU32BE(primary, mpfAbs+f.size0Off, uint32(primaryLen))
	putU32BE(primary, mpfAbs+f.off0Off, 0)
	putU32BE(primary, mpfAbs+f.size1Off, uint32(len(gmFinal)))
	putU32BE(primary, mpfAbs+f.off1Off, uint32(primaryLen-endianAbs))

	// 5) concatenate.
	out := make([]byte, 0, primaryLen+len(gmFinal))
	out = append(out, primary...)
	out = append(out, gmFinal...)
	return out, nil
}

func encodeGainMapJPEG(gm *gainmap.GainMap, quality int) ([]byte, error) {
	var img image.Image
	if gm.Channels == 1 {
		gr := image.NewGray(image.Rect(0, 0, gm.W, gm.H))
		copy(gr.Pix, gm.Pix)
		img = gr
	} else {
		rgba := image.NewRGBA(image.Rect(0, 0, gm.W, gm.H))
		for p := range gm.W * gm.H {
			rgba.Pix[p*4] = gm.Pix[p*3]
			rgba.Pix[p*4+1] = gm.Pix[p*3+1]
			rgba.Pix[p*4+2] = gm.Pix[p*3+2]
			rgba.Pix[p*4+3] = 255
		}
		img = rgba
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// insertSegments returns a copy of base with the given marker segments inserted after the leading
// APPn block (before the first non-APPn marker), dropping any existing XMP (APP1), MPF (APP2) or
// ISO 21496-1 (APP2) segments — all three describe a previous encode. Any ICC profile is kept.
// It also returns the absolute start offset of each inserted segment.
func insertSegments(base []byte, segs [][]byte) ([]byte, []int, error) {
	if len(base) < 2 || base[0] != 0xFF || base[1] != 0xD8 {
		return nil, nil, errors.New("not a JPEG")
	}
	out := make([]byte, 0, len(base)+segLen(segs))
	out = append(out, 0xFF, 0xD8)
	abs := make([]int, 0, len(segs))
	inserted := false
	doInsert := func() {
		for _, s := range segs {
			abs = append(abs, len(out))
			out = append(out, s...)
		}
		inserted = true
	}

	i := 2
	for i+1 < len(base) {
		if base[i] != 0xFF {
			break // unexpected; copy remainder below
		}
		marker := base[i+1]
		// Fill bytes: any run of 0xFF between markers is padding; skip it.
		if marker == 0xFF {
			i++
			continue
		}
		if marker == 0xD9 { // EOI: the image ends here, whatever follows it in base
			if !inserted {
				doInsert()
			}
			out = append(out, 0xFF, 0xD9)
			return out, abs, nil
		}
		// Standalone markers carry no length payload (TEM, RST0..RST7).
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			if !inserted {
				doInsert()
			}
			out = append(out, base[i:i+2]...)
			i += 2
			continue
		}
		isAPPn := marker >= 0xE0 && marker <= 0xEF
		if !isAPPn && !inserted {
			doInsert() // first non-APPn (DQT/DHT/SOF/SOS) => insert before it
		}
		if marker == 0xDA { // SOS: copy the scan verbatim, up to the image's own EOI
			out = append(out, base[i:primaryEnd(base, i)]...)
			return out, abs, nil
		}
		if i+4 > len(base) {
			break
		}
		segLength := int(base[i+2])<<8 | int(base[i+3])
		end := i + 2 + segLength
		if end > len(base) || segLength < 2 {
			return nil, nil, fmt.Errorf("invalid segment length %d at %d", segLength, i)
		}
		seg := base[i:end]
		// A stale XMP, MPF or ISO block describes the previous encode and would contradict
		// the one being written. An ICC profile is not in that set: it describes the base
		// image's pixels, which this encode does not touch.
		drop := isAPPn && (isXMPSeg(seg, marker) || isMPFSeg(seg, marker) || isISOSeg(seg, marker))
		if !drop {
			out = append(out, seg...)
		}
		i = end
	}
	if !inserted {
		doInsert()
	}
	out = append(out, base[i:]...)
	return out, abs, nil
}

// primaryEnd returns the offset just past the base image's own EOI, scanning forward from
// the SOS marker at sos. Entropy-coded data is walked by the JPEG rules — FF 00 is a
// stuffed data byte, FF D0..D7 are restart markers, a run of FF is fill — and any other
// marker introduces a length-prefixed segment, which is how a progressive file's second
// scan (and any DHT/DRI/COM between scans) is skipped without mistaking payload bytes for
// an EOI. If the image carries no EOI, the end of the input is returned.
func primaryEnd(base []byte, sos int) int {
	i := sos
	for i+1 < len(base) {
		if base[i] != 0xFF {
			i++
			continue
		}
		switch m := base[i+1]; {
		case m == 0x00: // stuffed data byte
			i += 2
		case m == 0xFF: // fill byte; the marker may be the next one along
			i++
		case m == 0xD9: // EOI
			return i + 2
		case m == 0x01, m >= 0xD0 && m <= 0xD7: // TEM, RSTn: no payload
			i += 2
		default: // a length-prefixed segment (SOS, DHT, DRI, COM, ...)
			if i+4 > len(base) {
				return len(base)
			}
			n := int(base[i+2])<<8 | int(base[i+3])
			if n < 2 || i+2+n > len(base) {
				return len(base)
			}
			i += 2 + n
		}
	}
	return len(base)
}

// isXMPSeg reports whether seg is an XMP APP1 segment. The namespace must sit immediately
// after the 2-byte length field, where the XMP spec puts it — searching the whole segment
// would also match an Exif APP1 that embeds an XMP packet in TIFF tag 0x02BC, and dropping
// that segment would take the camera's Exif with it.
func isXMPSeg(seg []byte, marker byte) bool {
	const ns = "http://ns.adobe.com/xap/1.0/"
	return marker == 0xE1 && len(seg) >= 4+len(ns) && string(seg[4:4+len(ns)]) == ns
}
func isMPFSeg(seg []byte, marker byte) bool {
	return marker == 0xE2 && len(seg) >= 8 && bytes.Equal(seg[4:8], []byte("MPF\x00"))
}

func segLen(segs [][]byte) (n int) {
	for _, s := range segs {
		n += len(s)
	}
	return
}

func putU32BE(b []byte, off int, v uint32) {
	binary.BigEndian.PutUint32(b[off:off+4], v)
}
