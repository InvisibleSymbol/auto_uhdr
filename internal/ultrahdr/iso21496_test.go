package ultrahdr

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"

	"github.com/invis/arw2uhdr/internal/gainmap"
)

// rgbMeta is a per-channel gain map's metadata: the case that cannot be written as XMP
// attributes and therefore the case the ISO segment exists for.
func rgbMeta() gainmap.Metadata {
	return gainmap.Metadata{
		MultiChannel: true,
		MinLog2:      [3]float64{0, -0.25, 0.125},
		MaxLog2:      [3]float64{1.5, 1.75, 2.0},
		Gamma:        [3]float64{1, 1, 1.25},
		OffsetSDR:    [3]float64{1.0 / 64, 1.0 / 64, 1.0 / 64},
		OffsetHDR:    [3]float64{1.0 / 64, 1.0 / 64, 1.0 / 64},
		CapacityMin:  0,
		CapacityMax:  2.0,
	}
}

// TestISOPayloadByteLayout pins the wire format against the layout read out of libultrahdr
// v1.4.0 (lib/src/gainmapmetadata.cpp, encodeGainmapMetadata). The expected bytes are built
// here field by field rather than pasted as a literal, so the test states the layout instead
// of merely recording whatever the encoder happened to emit.
func TestISOPayloadByteLayout(t *testing.T) {
	m := rgbMeta()
	f, err := isoFracFromMetadata(m)
	if err != nil {
		t.Fatal(err)
	}
	got := f.encode()

	// These values need one denominator each, so the compact common-denominator form does
	// not apply and the full per-value form is what must be written.
	if _, common := f.commonDenominator(3); common {
		t.Fatalf("fixture accidentally shares a denominator; it is meant to exercise the full form")
	}

	var want []byte
	want = binary.BigEndian.AppendUint16(want, 0) // minimum_version
	want = binary.BigEndian.AppendUint16(want, 0) // writer_version
	// multi-channel (bit 7) + use-base-colour-space (bit 6); not backward, not common denom.
	want = append(want, 0x80|0x40)
	want = binary.BigEndian.AppendUint32(want, f.baseHeadroomN)
	want = binary.BigEndian.AppendUint32(want, f.baseHeadroomD)
	want = binary.BigEndian.AppendUint32(want, f.altHeadroomN)
	want = binary.BigEndian.AppendUint32(want, f.altHeadroomD)
	for c := range 3 {
		want = binary.BigEndian.AppendUint32(want, uint32(f.minN[c]))
		want = binary.BigEndian.AppendUint32(want, f.minD[c])
		want = binary.BigEndian.AppendUint32(want, uint32(f.maxN[c]))
		want = binary.BigEndian.AppendUint32(want, f.maxD[c])
		want = binary.BigEndian.AppendUint32(want, f.gammaN[c])
		want = binary.BigEndian.AppendUint32(want, f.gammaD[c])
		want = binary.BigEndian.AppendUint32(want, uint32(f.baseOffN[c]))
		want = binary.BigEndian.AppendUint32(want, f.baseOffD[c])
		want = binary.BigEndian.AppendUint32(want, uint32(f.altOffN[c]))
		want = binary.BigEndian.AppendUint32(want, f.altOffD[c])
	}
	if !bytes.Equal(got, want) {
		t.Errorf("payload layout differs\n got %x\nwant %x", got, want)
	}
	// 4 version bytes + 1 flags + 16 headroom + 3*40 per-channel.
	if len(got) != 4+1+16+3*40 {
		t.Errorf("payload is %d bytes, want %d", len(got), 4+1+16+3*40)
	}
}

// The single-channel case must collapse to one channel of values and clear the multi-channel
// flag, exactly as libultrahdr does when allChannelsIdentical() holds.
func TestISOPayloadSingleChannelCollapses(t *testing.T) {
	m := rgbMeta()
	m.MultiChannel = false
	m.MinLog2 = [3]float64{0, 0, 0}
	m.MaxLog2 = [3]float64{1.5, 1.5, 1.5}
	m.Gamma = [3]float64{1, 1, 1}
	f, err := isoFracFromMetadata(m)
	if err != nil {
		t.Fatal(err)
	}
	if f.channels() != 1 {
		t.Fatalf("channels() = %d for identical channels, want 1", f.channels())
	}
	b := f.encode()
	if b[4]&isoMultiChannelMask != 0 {
		t.Errorf("flags = %#02x: the multi-channel bit is set for a single-channel map", b[4])
	}
	back, err := decodeISOPayload(b)
	if err != nil {
		t.Fatal(err)
	}
	// One channel on the wire means "the same for all three" on the way back out.
	got := back.metadata()
	if got.MultiChannel {
		t.Error("round trip reports MultiChannel for a single-channel segment")
	}
	for c := range 3 {
		if math.Abs(got.MaxLog2[c]-1.5) > 1e-9 {
			t.Errorf("MaxLog2[%d] = %v, want 1.5", c, got.MaxLog2[c])
		}
	}
}

// TestISOPayloadRoundTrip is the substantive check: metadata in, segment out, segment parsed
// back, and every value recovered. The rationals are exact where the input is a dyadic
// fraction and within the continued-fraction search's own tolerance elsewhere.
func TestISOPayloadRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name string
		m    gainmap.Metadata
	}{
		{"rgb", rgbMeta()},
		{"single", gainmap.Metadata{
			MaxLog2: [3]float64{1.5, 1.5, 1.5}, Gamma: [3]float64{1, 1, 1},
			OffsetSDR: [3]float64{1.0 / 64, 1.0 / 64, 1.0 / 64},
			OffsetHDR: [3]float64{1.0 / 64, 1.0 / 64, 1.0 / 64}, CapacityMax: 1.5,
		}},
		{"negative-min", gainmap.Metadata{
			MultiChannel: true,
			MinLog2:      [3]float64{-1.5, -0.75, -2.25},
			MaxLog2:      [3]float64{3, 3, 3}, Gamma: [3]float64{1, 1, 1},
			CapacityMin: 0.5, CapacityMax: 3,
		}},
		{"awkward-floats", gainmap.Metadata{
			MultiChannel: true,
			MinLog2:      [3]float64{0.1, 0.2, 0.3},
			MaxLog2:      [3]float64{1.6584, 1.7182818, 2.7182818},
			Gamma:        [3]float64{0.9, 1.1, 1.3},
			OffsetSDR:    [3]float64{0.015625, 0.03125, 0.0078125},
			OffsetHDR:    [3]float64{0.001, 0.002, 0.003},
			CapacityMin:  0.125, CapacityMax: 2.7182818,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := isoFracFromMetadata(tc.m)
			if err != nil {
				t.Fatal(err)
			}
			back, err := decodeISOPayload(f.encode())
			if err != nil {
				t.Fatal(err)
			}
			got := back.metadata()
			// float32 is the input domain of libultrahdr's fraction search, which this
			// port matches deliberately, so ~1e-7 relative is the floor.
			const tol = 1e-6
			check := func(what string, c int, want, have float64) {
				if math.Abs(want-have) > tol*math.Max(1, math.Abs(want)) {
					t.Errorf("%s[%d]: encoded %v, recovered %v", what, c, want, have)
				}
			}
			for c := range 3 {
				check("MinLog2", c, tc.m.MinLog2[c], got.MinLog2[c])
				check("MaxLog2", c, tc.m.MaxLog2[c], got.MaxLog2[c])
				check("Gamma", c, tc.m.Gamma[c], got.Gamma[c])
				check("OffsetSDR", c, tc.m.OffsetSDR[c], got.OffsetSDR[c])
				check("OffsetHDR", c, tc.m.OffsetHDR[c], got.OffsetHDR[c])
			}
			check("CapacityMin", 0, tc.m.CapacityMin, got.CapacityMin)
			check("CapacityMax", 0, tc.m.CapacityMax, got.CapacityMax)
		})
	}
}

// The decoder must refuse the three things libultrahdr's refuses, rather than returning
// plausible-looking values built from garbage.
func TestISODecoderRefusals(t *testing.T) {
	good := func() []byte {
		f, err := isoFracFromMetadata(rgbMeta())
		if err != nil {
			t.Fatal(err)
		}
		return f.encode()
	}
	t.Run("nonzero minimum_version", func(t *testing.T) {
		b := good()
		binary.BigEndian.PutUint16(b, 1)
		if _, err := decodeISOPayload(b); err == nil {
			t.Error("accepted minimum_version 1")
		}
	})
	t.Run("truncated", func(t *testing.T) {
		b := good()
		if _, err := decodeISOPayload(b[:len(b)-3]); err == nil {
			t.Error("accepted a payload cut short of its last field")
		}
	})
	t.Run("zero denominator", func(t *testing.T) {
		b := good()
		// The first per-channel denominator sits after 4 version bytes, 1 flag byte and
		// the 16 bytes of headroom rationals, then past the 4-byte min numerator.
		binary.BigEndian.PutUint32(b[4+1+16+4:], 0)
		if _, err := decodeISOPayload(b); err == nil {
			t.Error("accepted a zero denominator")
		}
	})
	t.Run("empty", func(t *testing.T) {
		if _, err := decodeISOPayload(nil); err == nil {
			t.Error("accepted an empty payload")
		}
	})
}

// The APP2 framing: marker, a big-endian length that counts itself, the NUL-terminated
// namespace, then the payload. libultrahdr computes the same length as
// 2 + isoNameSpaceLength + payload (jpegr.cpp:1154).
func TestISOSegmentFraming(t *testing.T) {
	payload := []byte{1, 2, 3, 4, 5}
	seg, err := app2ISO(payload)
	if err != nil {
		t.Fatal(err)
	}
	if seg[0] != 0xFF || seg[1] != 0xE2 {
		t.Errorf("marker = %#02x %#02x, want FF E2", seg[0], seg[1])
	}
	gotLen := int(seg[2])<<8 | int(seg[3])
	wantLen := 2 + len(isoNamespace) + 1 + len(payload)
	if gotLen != wantLen {
		t.Errorf("length field = %d, want %d", gotLen, wantLen)
	}
	if gotLen+2 != len(seg) {
		t.Errorf("segment is %d bytes but its length field covers %d", len(seg), gotLen+2)
	}
	if string(seg[4:4+len(isoNamespace)]) != isoNamespace || seg[4+len(isoNamespace)] != 0 {
		t.Errorf("identifier = %q, want %q followed by NUL", seg[4:4+len(isoNamespace)+1], isoNamespace)
	}
	if !isISOSeg(seg, 0xE2) {
		t.Error("isISOSeg does not recognise a segment app2ISO just built")
	}
	if len(isoNamespace)+1 != 28 {
		t.Errorf("identifier is %d bytes, libultrahdr writes 28", len(isoNamespace)+1)
	}
	// The primary's stub is the namespace plus a bare version pair: 2+28+4 = 34, +2 marker.
	if stub := isoPrimarySegment(); len(stub) != 36 {
		t.Errorf("primary ISO stub is %d bytes, want 36", len(stub))
	}
}

// End to end: an encoded file must carry the metadata segment on the gain map (where the
// values live) and the version stub on the primary, and the segment must parse back to the
// metadata that went in.
func TestEncodeWritesISOSegment(t *testing.T) {
	base := realisticBase(t, 64, 48, false)
	gm, _ := sampleGainMap(24, 16)
	meta := rgbMeta()

	out, err := Encode(base, gm, meta, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	gmStart, _, err := locateGainMap(out)
	if err != nil {
		t.Fatal(err)
	}
	primary, gainMap := out[:gmStart], out[gmStart:]

	stub := findISOGainMapMetadata(primary)
	if len(stub) != 4 {
		t.Errorf("primary carries a %d-byte ISO payload, want the 4-byte version stub", len(stub))
	}
	payload := findISOGainMapMetadata(gainMap)
	if len(payload) <= 4 {
		t.Fatalf("gain map carries no ISO 21496-1 metadata (payload %d bytes)", len(payload))
	}
	back, err := decodeISOPayload(payload)
	if err != nil {
		t.Fatalf("the segment this package just wrote does not parse: %v", err)
	}
	got := back.metadata()
	for c := range 3 {
		if math.Abs(got.MaxLog2[c]-meta.MaxLog2[c]) > 1e-6 {
			t.Errorf("MaxLog2[%d]: wrote %v, read back %v", c, meta.MaxLog2[c], got.MaxLog2[c])
		}
	}
	if math.Abs(got.CapacityMax-meta.CapacityMax) > 1e-6 {
		t.Errorf("CapacityMax: wrote %v, read back %v", meta.CapacityMax, got.CapacityMax)
	}
	// The XMP is written alongside, not replaced.
	if p := findXMPPacket(gainMap); p == nil {
		t.Error("the ISO segment displaced the hdrgm XMP; both must be present")
	}
}

// NoISO21496 must suppress both segments, and the file must stay valid without them.
func TestEncodeWithoutISOSegment(t *testing.T) {
	base := realisticBase(t, 64, 48, false)
	gm, meta := sampleGainMap(24, 16)
	o := DefaultOptions()
	o.NoISO21496 = true
	out, err := Encode(base, gm, meta, o)
	if err != nil {
		t.Fatal(err)
	}
	if findISOGainMapMetadata(out) != nil {
		t.Error("NoISO21496 is set but an ISO segment was written")
	}
	if err := Verify(out); err != nil {
		t.Errorf("a file without the ISO segment must still verify: %v", err)
	}
}

// Re-encoding must not accumulate ISO segments: the stale one describes the previous encode.
func TestReEncodeReplacesISOSegment(t *testing.T) {
	base := realisticBase(t, 64, 48, false)
	gm, _ := sampleGainMap(24, 16)
	once, err := Encode(base, gm, rgbMeta(), DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	twice, err := Encode(once, gm, rgbMeta(), DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	gmStart, _, err := locateGainMap(twice)
	if err != nil {
		t.Fatal(err)
	}
	if n := countMarkers(t, twice[:gmStart], 0xE2, isoNamespace); n != 1 {
		t.Errorf("re-encoded primary carries %d ISO segments, want 1", n)
	}
	if n := countMarkers(t, twice[gmStart:], 0xE2, isoNamespace); n != 1 {
		t.Errorf("re-encoded gain map carries %d ISO segments, want 1", n)
	}
}

// The fraction search is a port; check it against values whose exact rational form is known,
// and against the invariants the caller relies on.
func TestFloatToFraction(t *testing.T) {
	for _, tc := range []struct {
		v        float64
		num, den uint32
	}{
		{0, 0, 1},
		{1, 1, 1},
		{1.5, 3, 2},
		{0.015625, 1, 64}, // the default SDR/HDR offset
		{2.25, 9, 4},
		{3, 3, 1},
	} {
		n, d, ok := floatToUnsignedFraction(tc.v, math.MaxUint32)
		if !ok {
			t.Errorf("%v: not representable", tc.v)
			continue
		}
		if n != tc.num || d != tc.den {
			t.Errorf("%v => %d/%d, want %d/%d", tc.v, n, d, tc.num, tc.den)
		}
	}
	// Signed values keep the magnitude inside int32 and carry the sign on the numerator.
	n, d, ok := floatToSignedFraction(-1.5)
	if !ok || n != -3 || d != 2 {
		t.Errorf("-1.5 => %d/%d (ok=%v), want -3/2", n, d, ok)
	}
	// Non-representable inputs are refused, not silently coerced.
	for _, v := range []float64{math.NaN(), -1, math.Inf(1)} {
		if _, _, ok := floatToUnsignedFraction(v, math.MaxUint32); ok {
			t.Errorf("floatToUnsignedFraction accepted %v", v)
		}
	}
	// An irrational must still land within float32 precision of the input.
	for _, v := range []float64{math.Pi / 4, 1.6584, 0.1, 2.718281828} {
		n, d, ok := floatToUnsignedFraction(v, math.MaxUint32)
		if !ok {
			t.Errorf("%v: not representable", v)
			continue
		}
		if got := float64(n) / float64(d); math.Abs(got-v) > 1e-6*v {
			t.Errorf("%v => %d/%d = %v", v, n, d, got)
		}
	}
}
