package ultrahdr

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/invis/arw2uhdr/internal/gainmap"
)

// ISO 21496-1 gain-map metadata, the binary alternative to the hdrgm XMP packet.
//
// Every byte of this layout was read out of libultrahdr v1.4.0 — lib/src/gainmapmetadata.cpp
// (encodeGainmapMetadata / decodeGainmapMetadata) and lib/src/jpegr.cpp (the APP2 framing) —
// at commit ad4a92e, because that is the reference encoder and decoder the Android platform
// ships. The ISO text itself is paywalled; libultrahdr's implementation of it is not, and it
// is the one that has to accept our output.
//
// Why write it at all when the file already carries hdrgm XMP: libultrahdr's
// JpegR::parseGainMapMetadata (jpegr.cpp:1350) reads the ISO block *in preference to* the XMP
// one — `if (iso_size > 0) {...} else if (xmp_size > 0) {...}`. Its XMP reader only understands
// attribute-form properties, so a per-channel (rdf:Seq) gain map is unreadable to it; the ISO
// block carries per-channel values natively and takes priority, which is what makes an RGB
// gain map readable by libultrahdr at all. See [Compatibility] for the full parser picture.
const (
	// isoNamespace is the APP2 identifier string. On the wire it is followed by a NUL, so
	// the identifier occupies len(isoNamespace)+1 = 28 bytes (jpegr.cpp:1123).
	isoNamespace = "urn:iso:std:iso:ts:21496:-1"

	isoMultiChannelMask      = 1 << 7 // kIsMultiChannelMask: set => three channels follow
	isoUseBaseColorSpaceMask = 1 << 6 // kUseBaseColorSpaceMask: map lives in the base's space
	isoBackwardDirectionMask = 1 << 2 // base is the HDR rendition (we never set this)
	isoCommonDenominatorMask = 1 << 3 // one shared denominator instead of one per value
)

// isoFrac is ISO 21496-1 gain-map metadata in the exact rational form the segment stores:
// every quantity is a numerator/denominator pair, signed where the value may go negative.
// It mirrors libultrahdr's uhdr_gainmap_metadata_frac field for field so the two encoders
// can be compared directly.
//
// Units differ from the struct's linear-sounding names, and getting this wrong would produce
// a plausible but meaningless segment: min/max and both headrooms are log2 values (libultrahdr
// stores log2(max_content_boost) and log2(hdr_capacity_max)), while gamma and the two offsets
// are linear. [gainmap.Metadata] already holds the first group in the log2 domain, so those
// transfer across unchanged.
type isoFrac struct {
	minN     [3]int32  // log2(min content boost) per channel
	minD     [3]uint32 //
	maxN     [3]int32  // log2(max content boost) per channel
	maxD     [3]uint32 //
	gammaN   [3]uint32 // linear
	gammaD   [3]uint32 //
	baseOffN [3]int32  // offset added to the base (SDR) sample, linear
	baseOffD [3]uint32 //
	altOffN  [3]int32  // offset added to the alternate (HDR) sample, linear
	altOffD  [3]uint32 //

	baseHeadroomN, baseHeadroomD uint32 // log2(hdr_capacity_min)
	altHeadroomN, altHeadroomD   uint32 // log2(hdr_capacity_max)

	backwardDirection bool // the base image is the HDR rendition
	useBaseColorSpace bool // the gain map is expressed in the base image's colour space
}

// channels reports how many channels of metadata the segment carries: 1 when all three are
// identical, 3 otherwise. This is the metadata channel count, not the gain map image's —
// a three-plane map whose three sets of values happen to match is written as one channel,
// which is what libultrahdr does (gainmapmetadata.cpp, allChannelsIdentical).
func (f *isoFrac) channels() int {
	same := func(n [3]int32, d [3]uint32) bool {
		return n[0] == n[1] && n[1] == n[2] && d[0] == d[1] && d[1] == d[2]
	}
	sameU := func(n, d [3]uint32) bool {
		return n[0] == n[1] && n[1] == n[2] && d[0] == d[1] && d[1] == d[2]
	}
	if same(f.minN, f.minD) && same(f.maxN, f.maxD) && sameU(f.gammaN, f.gammaD) &&
		same(f.baseOffN, f.baseOffD) && same(f.altOffN, f.altOffD) {
		return 1
	}
	return 3
}

// commonDenominator reports whether every value already shares the base headroom's
// denominator, in which case the compact form stores it once.
func (f *isoFrac) commonDenominator(channels int) (uint32, bool) {
	d := f.baseHeadroomD
	if f.altHeadroomD != d {
		return d, false
	}
	for c := range channels {
		if f.minD[c] != d || f.maxD[c] != d || f.gammaD[c] != d ||
			f.baseOffD[c] != d || f.altOffD[c] != d {
			return d, false
		}
	}
	return d, true
}

// encode serialises the metadata payload: everything after the 28-byte APP2 identifier and
// before the next marker. All fields are big-endian, signed values are two's complement,
// and there is no padding and no internal length prefix.
func (f *isoFrac) encode() []byte {
	channels := f.channels()
	var flags byte
	if channels == 3 {
		flags |= isoMultiChannelMask
	}
	if f.useBaseColorSpace {
		flags |= isoUseBaseColorSpaceMask
	}
	if f.backwardDirection {
		flags |= isoBackwardDirectionMask
	}
	denom, common := f.commonDenominator(channels)
	if common {
		flags |= isoCommonDenominatorMask
	}

	b := make([]byte, 0, 5+4+8+channels*40)
	b = binary.BigEndian.AppendUint16(b, 0) // minimum_version: 0, or a reader must refuse it
	b = binary.BigEndian.AppendUint16(b, 0) // writer_version
	b = append(b, flags)

	if common {
		b = binary.BigEndian.AppendUint32(b, denom)
		b = binary.BigEndian.AppendUint32(b, f.baseHeadroomN)
		b = binary.BigEndian.AppendUint32(b, f.altHeadroomN)
		for c := range channels {
			b = appendS32(b, f.minN[c])
			b = appendS32(b, f.maxN[c])
			b = binary.BigEndian.AppendUint32(b, f.gammaN[c])
			b = appendS32(b, f.baseOffN[c])
			b = appendS32(b, f.altOffN[c])
		}
		return b
	}
	b = binary.BigEndian.AppendUint32(b, f.baseHeadroomN)
	b = binary.BigEndian.AppendUint32(b, f.baseHeadroomD)
	b = binary.BigEndian.AppendUint32(b, f.altHeadroomN)
	b = binary.BigEndian.AppendUint32(b, f.altHeadroomD)
	for c := range channels {
		b = appendS32(b, f.minN[c])
		b = binary.BigEndian.AppendUint32(b, f.minD[c])
		b = appendS32(b, f.maxN[c])
		b = binary.BigEndian.AppendUint32(b, f.maxD[c])
		b = binary.BigEndian.AppendUint32(b, f.gammaN[c])
		b = binary.BigEndian.AppendUint32(b, f.gammaD[c])
		b = appendS32(b, f.baseOffN[c])
		b = binary.BigEndian.AppendUint32(b, f.baseOffD[c])
		b = appendS32(b, f.altOffN[c])
		b = binary.BigEndian.AppendUint32(b, f.altOffD[c])
	}
	return b
}

// appendS32 writes a signed 32-bit value big-endian. Two's complement, so the bytes are
// identical to the unsigned reinterpretation — which is exactly what libultrahdr's
// streamWriteS32 does (it is streamWriteU32 with a different parameter type).
func appendS32(b []byte, v int32) []byte {
	return binary.BigEndian.AppendUint32(b, uint32(v))
}

// decodeISOPayload parses a payload produced by [isoFrac.encode]. It exists so the encoder
// can be verified against its own output and against libultrahdr's, and it enforces the same
// three refusals libultrahdr's decoder does: a nonzero minimum_version, a channel count
// outside {1,3}, and a zero denominator.
func decodeISOPayload(b []byte) (isoFrac, error) {
	var f isoFrac
	r := &beReader{b: b}
	minVersion := r.u16()
	r.u16() // writer_version: advisory, any value is readable
	if r.err != nil {
		return f, r.err
	}
	if minVersion != 0 {
		return f, fmt.Errorf("ISO 21496-1: minimum_version %d, only 0 is defined", minVersion)
	}
	flags := r.u8()
	if r.err != nil {
		return f, r.err
	}
	channels := 1
	if flags&isoMultiChannelMask != 0 {
		channels = 3
	}
	f.useBaseColorSpace = flags&isoUseBaseColorSpaceMask != 0
	f.backwardDirection = flags&isoBackwardDirectionMask != 0

	if flags&isoCommonDenominatorMask != 0 {
		d := r.u32()
		f.baseHeadroomN, f.baseHeadroomD = r.u32(), d
		f.altHeadroomN, f.altHeadroomD = r.u32(), d
		for c := range channels {
			f.minN[c], f.minD[c] = r.s32(), d
			f.maxN[c], f.maxD[c] = r.s32(), d
			f.gammaN[c], f.gammaD[c] = r.u32(), d
			f.baseOffN[c], f.baseOffD[c] = r.s32(), d
			f.altOffN[c], f.altOffD[c] = r.s32(), d
		}
	} else {
		f.baseHeadroomN, f.baseHeadroomD = r.u32(), r.u32()
		f.altHeadroomN, f.altHeadroomD = r.u32(), r.u32()
		for c := range channels {
			f.minN[c], f.minD[c] = r.s32(), r.u32()
			f.maxN[c], f.maxD[c] = r.s32(), r.u32()
			f.gammaN[c], f.gammaD[c] = r.u32(), r.u32()
			f.baseOffN[c], f.baseOffD[c] = r.s32(), r.u32()
			f.altOffN[c], f.altOffD[c] = r.s32(), r.u32()
		}
	}
	if r.err != nil {
		return f, r.err
	}
	if channels == 1 {
		// One channel on the wire means "the same for all three".
		for c := 1; c < 3; c++ {
			f.minN[c], f.minD[c] = f.minN[0], f.minD[0]
			f.maxN[c], f.maxD[c] = f.maxN[0], f.maxD[0]
			f.gammaN[c], f.gammaD[c] = f.gammaN[0], f.gammaD[0]
			f.baseOffN[c], f.baseOffD[c] = f.baseOffN[0], f.baseOffD[0]
			f.altOffN[c], f.altOffD[c] = f.altOffN[0], f.altOffD[0]
		}
	}
	if f.baseHeadroomD == 0 || f.altHeadroomD == 0 {
		return f, errors.New("ISO 21496-1: zero denominator in an HDR headroom")
	}
	for c := range 3 {
		if f.minD[c] == 0 || f.maxD[c] == 0 || f.gammaD[c] == 0 ||
			f.baseOffD[c] == 0 || f.altOffD[c] == 0 {
			return f, fmt.Errorf("ISO 21496-1: zero denominator in channel %d", c)
		}
	}
	return f, nil
}

// beReader reads big-endian fields, latching the first short read rather than panicking so
// the caller can check once at the end.
type beReader struct {
	b   []byte
	i   int
	err error
}

func (r *beReader) take(n int) []byte {
	if r.err != nil {
		return make([]byte, n)
	}
	if r.i+n > len(r.b) {
		r.err = fmt.Errorf("ISO 21496-1: payload ends after %d bytes, need %d", len(r.b), r.i+n)
		return make([]byte, n)
	}
	s := r.b[r.i : r.i+n]
	r.i += n
	return s
}

func (r *beReader) u8() uint8   { return r.take(1)[0] }
func (r *beReader) u16() uint16 { return binary.BigEndian.Uint16(r.take(2)) }
func (r *beReader) u32() uint32 { return binary.BigEndian.Uint32(r.take(4)) }
func (r *beReader) s32() int32  { return int32(r.u32()) }

// isoFracFromMetadata converts hdrgm metadata into the ISO rational form.
//
// Every conversion goes through the same continued-fraction search libultrahdr uses, on
// float32 inputs, so the numerators and denominators match what libultrahdr would have
// written for the same values.
func isoFracFromMetadata(m gainmap.Metadata) (isoFrac, error) {
	var f isoFrac
	f.backwardDirection = m.BaseIsHDR
	// The gain map is computed from the base image's own primaries, so it is expressed in
	// the base colour space rather than carrying one of its own.
	f.useBaseColorSpace = true

	sign := func(v float64, what string, c int) (int32, uint32, error) {
		n, d, ok := floatToSignedFraction(v)
		if !ok {
			return 0, 0, fmt.Errorf("ISO 21496-1: %s[%d] = %v is not representable as a rational", what, c, v)
		}
		return n, d, nil
	}
	unsign := func(v float64, what string, c int) (uint32, uint32, error) {
		n, d, ok := floatToUnsignedFraction(v, math.MaxUint32)
		if !ok {
			return 0, 0, fmt.Errorf("ISO 21496-1: %s[%d] = %v is not representable as a rational", what, c, v)
		}
		return n, d, nil
	}

	var err error
	for c := range 3 {
		if f.minN[c], f.minD[c], err = sign(m.MinLog2[c], "GainMapMin", c); err != nil {
			return f, err
		}
		if f.maxN[c], f.maxD[c], err = sign(m.MaxLog2[c], "GainMapMax", c); err != nil {
			return f, err
		}
		if f.gammaN[c], f.gammaD[c], err = unsign(m.Gamma[c], "Gamma", c); err != nil {
			return f, err
		}
		if f.baseOffN[c], f.baseOffD[c], err = sign(m.OffsetSDR[c], "OffsetSDR", c); err != nil {
			return f, err
		}
		if f.altOffN[c], f.altOffD[c], err = sign(m.OffsetHDR[c], "OffsetHDR", c); err != nil {
			return f, err
		}
	}
	if f.baseHeadroomN, f.baseHeadroomD, err = unsign(m.CapacityMin, "HDRCapacityMin", 0); err != nil {
		return f, err
	}
	if f.altHeadroomN, f.altHeadroomD, err = unsign(m.CapacityMax, "HDRCapacityMax", 0); err != nil {
		return f, err
	}
	return f, nil
}

// metadata reconstitutes hdrgm metadata from the rational form, for round-trip verification.
// MultiChannel reports whether the segment carried three distinct channels.
func (f *isoFrac) metadata() gainmap.Metadata {
	var m gainmap.Metadata
	m.MultiChannel = f.channels() == 3
	m.BaseIsHDR = f.backwardDirection
	for c := range 3 {
		m.MinLog2[c] = float64(f.minN[c]) / float64(f.minD[c])
		m.MaxLog2[c] = float64(f.maxN[c]) / float64(f.maxD[c])
		m.Gamma[c] = float64(f.gammaN[c]) / float64(f.gammaD[c])
		m.OffsetSDR[c] = float64(f.baseOffN[c]) / float64(f.baseOffD[c])
		m.OffsetHDR[c] = float64(f.altOffN[c]) / float64(f.altOffD[c])
	}
	m.CapacityMin = float64(f.baseHeadroomN) / float64(f.baseHeadroomD)
	m.CapacityMax = float64(f.altHeadroomN) / float64(f.altHeadroomD)
	return m
}

// floatToUnsignedFraction approximates a non-negative value as num/den by continued-fraction
// expansion, keeping num <= maxNumerator and den <= MaxUint32. It is a port of libultrahdr's
// floatToUnsignedFractionImpl (gainmapmath.cpp:1620) including its float32 input domain, so
// that the same value produces the same pair of integers in both implementations.
func floatToUnsignedFraction(value float64, maxNumerator uint32) (num, den uint32, ok bool) {
	v := float64(float32(value))
	if math.IsNaN(v) || v < 0 || v > float64(maxNumerator) {
		return 0, 0, false
	}
	// The largest denominator that still keeps the numerator inside maxNumerator.
	maxD := float64(math.MaxUint32)
	if v > 1 {
		maxD = math.Floor(float64(maxNumerator) / v)
	}

	den = 1
	previousD := uint32(0)
	currentV := v - math.Floor(v)
	// 39 is the worst case (the golden ratio); nearly everything converges in under 20.
	for range 39 {
		numeratorDouble := float64(den) * v
		if numeratorDouble > float64(maxNumerator) {
			return 0, 0, false
		}
		num = uint32(math.Round(numeratorDouble))
		if numeratorDouble == float64(num) {
			return num, den, true
		}
		currentV = 1.0 / currentV
		newD := float64(previousD) + math.Floor(currentV)*float64(den)
		if newD > maxD {
			return num, den, true // best achievable within the denominator budget
		}
		previousD = den
		if newD > float64(math.MaxUint32) {
			return 0, 0, false
		}
		den = uint32(newD)
		currentV -= math.Floor(currentV)
	}
	num = uint32(math.Round(float64(den) * v))
	return num, den, true
}

// floatToSignedFraction is floatToUnsignedFraction over |v| with the sign reapplied, so the
// numerator stays inside int32 (libultrahdr's floatToSignedFraction, gainmapmath.cpp:1670).
func floatToSignedFraction(value float64) (num int32, den uint32, ok bool) {
	n, d, ok := floatToUnsignedFraction(math.Abs(value), math.MaxInt32)
	if !ok {
		return 0, 0, false
	}
	num = int32(n)
	if value < 0 {
		num = -num
	}
	return num, d, true
}

// app2ISO frames an ISO 21496-1 payload as an APP2 segment: FF E2, a big-endian length that
// counts itself, the NUL-terminated namespace, then the payload.
func app2ISO(payload []byte) ([]byte, error) {
	total := 2 + len(isoNamespace) + 1 + len(payload)
	if total > 0xFFFF {
		return nil, fmt.Errorf("ISO 21496-1: %d-byte segment exceeds the 65535-byte APP2 limit", total)
	}
	seg := make([]byte, 0, total+2)
	seg = append(seg, 0xFF, 0xE2, byte(total>>8), byte(total))
	seg = append(seg, isoNamespace...)
	seg = append(seg, 0)
	seg = append(seg, payload...)
	return seg, nil
}

// isoGainMapSegment builds the APP2 segment that rides on the gain map image.
func isoGainMapSegment(m gainmap.Metadata) ([]byte, error) {
	f, err := isoFracFromMetadata(m)
	if err != nil {
		return nil, err
	}
	return app2ISO(f.encode())
}

// isoPrimarySegment builds the 36-byte stub the primary image carries: the namespace plus
// a bare version pair and nothing else. libultrahdr writes exactly this (jpegr.cpp:1249) —
// it marks the file as ISO-aware while the real metadata rides on the gain map.
func isoPrimarySegment() []byte {
	seg, err := app2ISO([]byte{0, 0, 0, 0}) // minimum_version 0, writer_version 0
	if err != nil {
		panic("unreachable: the 4-byte ISO stub cannot overflow an APP2 segment: " + err.Error())
	}
	return seg
}

// isISOSeg reports whether seg is an ISO 21496-1 APP2 segment. Like [isXMPSeg] the identifier
// must sit immediately after the length field, which is where the segment puts it.
func isISOSeg(seg []byte, marker byte) bool {
	return marker == 0xE2 && len(seg) >= 4+len(isoNamespace)+1 &&
		string(seg[4:4+len(isoNamespace)]) == isoNamespace && seg[4+len(isoNamespace)] == 0
}

// findISOGainMapMetadata returns the ISO 21496-1 payload carried by the given JPEG, or nil
// if it has none. A stub (the primary's 4-byte version-only block) is reported as present
// but carries no channel data, so it decodes to nothing useful and is returned as-is.
func findISOGainMapMetadata(jpg []byte) []byte {
	var found []byte
	scanSegments(jpg, func(marker byte, seg []byte) bool {
		if isISOSeg(seg, marker) {
			found = seg[4+len(isoNamespace)+1:]
			return false
		}
		return true
	})
	return found
}
