package ultrahdr

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// syntheticProfile returns n bytes shaped like an ICC profile: a big-endian size field, the
// 'acsp' signature at offset 36, and a body that is a distinct byte at every position so a
// reassembly that reorders or drops a chunk cannot pass by accident.
func syntheticProfile(n int) []byte {
	p := make([]byte, n)
	for i := range p {
		p[i] = byte(i*7 + i/251) // no period shorter than the profile itself
	}
	if n >= 40 { // anything shorter is a blob, not a profile shape
		binary.BigEndian.PutUint32(p, uint32(n))
		copy(p[36:], "acsp")
	}
	return p
}

// TestICCSegmentStructure checks the framing byte for byte against ICC.1 Annex B.4: APP2,
// a length that counts itself, the NUL-terminated identifier, then the 1-based chunk number
// and the total count. A profile that fits in one segment is still chunk 1 of 1.
func TestICCSegmentStructure(t *testing.T) {
	prof := syntheticProfile(300)
	segs, err := iccSegments(prof)
	if err != nil {
		t.Fatal(err)
	}
	if len(segs) != 1 {
		t.Fatalf("a 300-byte profile produced %d segments, want 1", len(segs))
	}
	seg := segs[0]

	want := []byte{0xFF, 0xE2}
	if !bytes.HasPrefix(seg, want) {
		t.Errorf("marker = % X, want % X", seg[:2], want)
	}
	declared := int(seg[2])<<8 | int(seg[3])
	if declared != len(seg)-2 {
		t.Errorf("length field = %d, want %d (the field counts itself but not the marker)",
			declared, len(seg)-2)
	}
	if got := string(seg[4 : 4+len(iccIdentifier)]); got != iccIdentifier {
		t.Errorf("identifier = %q, want %q", got, iccIdentifier)
	}
	if seg[4+len(iccIdentifier)] != 1 || seg[5+len(iccIdentifier)] != 1 {
		t.Errorf("chunk number/count = %d/%d, want 1/1",
			seg[4+len(iccIdentifier)], seg[5+len(iccIdentifier)])
	}
	if got := seg[6+len(iccIdentifier):]; !bytes.Equal(got, prof) {
		t.Errorf("payload is %d bytes, want the %d-byte profile verbatim", len(got), len(prof))
	}
	if !isICCSeg(seg, 0xE2) {
		t.Error("isICCSeg does not recognise a segment iccSegments just wrote")
	}
}

// A profile too large for one segment is split; the chunks must be numbered in order, all
// declare the same total, none may exceed the 2-byte length field, and concatenating them in
// number order must give the profile back.
func TestICCMultiChunkSplit(t *testing.T) {
	for _, size := range []int{iccChunkMax + 1, 2*iccChunkMax + 137, 3 * iccChunkMax} {
		prof := syntheticProfile(size)
		segs, err := iccSegments(prof)
		if err != nil {
			t.Fatalf("%d-byte profile: %v", size, err)
		}
		wantChunks := (size + iccChunkMax - 1) / iccChunkMax
		if len(segs) != wantChunks {
			t.Errorf("%d-byte profile split into %d chunks, want %d", size, len(segs), wantChunks)
			continue
		}
		var joined []byte
		for i, seg := range segs {
			if n := len(seg); n > 0xFFFF+2 {
				t.Errorf("chunk %d is %d bytes; the length field cannot express it", i+1, n)
			}
			if declared := int(seg[2])<<8 | int(seg[3]); declared != len(seg)-2 {
				t.Errorf("chunk %d length field = %d, want %d", i+1, declared, len(seg)-2)
			}
			num, count := seg[4+len(iccIdentifier)], seg[5+len(iccIdentifier)]
			if int(num) != i+1 || int(count) != wantChunks {
				t.Errorf("chunk %d declares %d of %d, want %d of %d",
					i+1, num, count, i+1, wantChunks)
			}
			joined = append(joined, seg[6+len(iccIdentifier):]...)
		}
		if !bytes.Equal(joined, prof) {
			t.Errorf("%d-byte profile: reassembled %d bytes that differ from the original",
				size, len(joined))
		}
	}
}

// The chunk counter is one byte, so there is a profile size beyond which the format simply
// cannot carry it. That has to be an error, not a silent truncation or a wrapped counter.
func TestICCProfileTooLargeForTheFormat(t *testing.T) {
	segs, err := iccSegments(syntheticProfile(iccMaxChunks*iccChunkMax + 1))
	if err == nil {
		t.Fatalf("a profile needing %d chunks was accepted, producing %d segments",
			iccMaxChunks+1, len(segs))
	}
	// The largest profile that does fit must still be accepted, so the boundary is exact.
	if _, err := iccSegments(syntheticProfile(iccMaxChunks * iccChunkMax)); err != nil {
		t.Errorf("the largest expressible profile was rejected: %v", err)
	}
	if segs, err := iccSegments(nil); err != nil || segs != nil {
		t.Errorf("an empty profile gave (%v, %v), want (nil, nil)", segs, err)
	}
}

// jpegWithSegments builds a minimal JPEG carrying the given segments ahead of the scan, so
// the reassembly path can be exercised on a real marker chain rather than on a slice of bytes.
func jpegWithSegments(t *testing.T, segs ...[]byte) []byte {
	t.Helper()
	body := tinyJPEG(t, 8, 8)
	out := []byte{0xFF, 0xD8}
	out = append(out, jfifAPP0()...)
	for _, s := range segs {
		out = append(out, s...)
	}
	return append(out, body[2:]...)
}

// Round trip through a JPEG's marker chain, including the multi-segment case.
func TestICCProfileRoundTripsThroughAJPEG(t *testing.T) {
	for _, size := range []int{1, 128, 4096, iccChunkMax, iccChunkMax + 1, 2*iccChunkMax + 9} {
		prof := syntheticProfile(size)
		segs, err := iccSegments(prof)
		if err != nil {
			t.Fatalf("%d bytes: %v", size, err)
		}
		jpg := jpegWithSegments(t, segs...)
		if !hasICCProfile(jpg) {
			t.Errorf("%d-byte profile: hasICCProfile = false", size)
		}
		if got := extractICCProfile(jpg); !bytes.Equal(got, prof) {
			t.Errorf("%d-byte profile: read back %d bytes, and they differ", size, len(got))
		}
	}
	if hasICCProfile(tinyJPEG(t, 8, 8)) {
		t.Error("hasICCProfile = true for a JPEG with no APP2 at all")
	}
	if got := extractICCProfile(tinyJPEG(t, 8, 8)); got != nil {
		t.Errorf("extractICCProfile returned %d bytes for a JPEG with no profile", len(got))
	}
}

// A broken chunk set must read as "no profile" rather than as a plausible-looking partial one:
// a truncated profile handed to a colour engine is worse than no profile.
func TestExtractICCProfileRefusesBrokenChunkSets(t *testing.T) {
	for _, tc := range []struct {
		name string
		segs [][]byte
	}{
		{"gap", [][]byte{iccChunk(1, 3, "aa"), iccChunk(3, 3, "cc")}},
		{"duplicate", [][]byte{iccChunk(1, 2, "aa"), iccChunk(1, 2, "bb")}},
		{"disagreeing totals", [][]byte{iccChunk(1, 2, "aa"), iccChunk(2, 3, "bb")}},
		{"zero chunk number", [][]byte{iccChunk(0, 1, "aa")}},
		{"number past the total", [][]byte{iccChunk(2, 1, "aa")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractICCProfile(jpegWithSegments(t, tc.segs...)); got != nil {
				t.Errorf("returned %d bytes from a %s chunk set", len(got), tc.name)
			}
		})
	}
	// Out-of-order chunks are legal — placement is by declared number, not by arrival.
	shuffled := jpegWithSegments(t, iccChunk(2, 2, "world"), iccChunk(1, 2, "hello "))
	if got := string(extractICCProfile(shuffled)); got != "hello world" {
		t.Errorf("out-of-order chunks reassembled to %q, want %q", got, "hello world")
	}
}

// iccChunk builds one ICC APP2 segment by hand, so a malformed set can be assembled without
// going through iccSegments (which never produces one).
func iccChunk(num, count byte, body string) []byte {
	payload := append([]byte(iccIdentifier), num, count)
	return markerSeg(0xE2, append(payload, body...))
}

// TestEncodeInsertsICCProfile is the S3 behaviour proper: a base with no profile of its own
// gets the caller's, and the finished Ultra HDR file reads back byte for byte.
func TestEncodeInsertsICCProfile(t *testing.T) {
	gm, meta := sampleGainMap(16, 12)
	for _, size := range []int{128, iccChunkMax + 64} {
		prof := syntheticProfile(size)
		base := tinyJPEG(t, 64, 48) // no APP2 of any kind
		if hasICCProfile(base) {
			t.Fatal("the fixture base already has a profile; this case tests the other path")
		}
		o := DefaultOptions()
		o.ICCProfile = prof
		out, err := Encode(base, gm, meta, o)
		if err != nil {
			t.Fatal(err)
		}
		if got := extractICCProfile(out); !bytes.Equal(got, prof) {
			t.Errorf("%d-byte profile: read back %d bytes and they differ", size, len(got))
		}
		wantChunks := (size + iccChunkMax - 1) / iccChunkMax
		if n := countMarkers(t, out, 0xE2, iccIdentifier); n != wantChunks {
			t.Errorf("%d-byte profile: %d ICC segments in the output, want %d", size, n, wantChunks)
		}
		if err := Verify(out); err != nil {
			t.Errorf("%d-byte profile: the file no longer verifies: %v", size, err)
		}
	}
}

// A base that already carries a profile keeps it, untouched, whatever the caller passes.
// The existing profile describes the pixels that are actually there; a supplied one is a
// guess about them, and overwriting would silently change the file's colour meaning.
func TestEncodeLeavesAnExistingICCProfileAlone(t *testing.T) {
	gm, meta := sampleGainMap(16, 12)
	base := realisticBase(t, 64, 48, false) // carries iccAPP2()
	original := extractICCProfile(base)
	if len(original) == 0 {
		t.Fatal("the fixture base has no profile; this case tests the other path")
	}

	o := DefaultOptions()
	o.ICCProfile = syntheticProfile(512) // deliberately different from the base's
	out, err := Encode(base, gm, meta, o)
	if err != nil {
		t.Fatal(err)
	}
	if got := extractICCProfile(out); !bytes.Equal(got, original) {
		t.Errorf("the base's own profile was replaced: %d bytes in, %d bytes out",
			len(original), len(got))
	}
	if n := countMarkers(t, out, 0xE2, iccIdentifier); n != 1 {
		t.Errorf("%d ICC segments in the output, want 1 — the caller's profile was appended "+
			"alongside the base's rather than skipped", n)
	}
}

// The encoder must not lose a source profile when the caller supplies none: the splice drops
// XMP, MPF and ISO segments (they describe a previous encode) but ICC is not one of those.
func TestEncodePreservesSourceProfileWithoutTheOption(t *testing.T) {
	gm, meta := sampleGainMap(16, 12)
	base := realisticBase(t, 64, 48, false)
	original := extractICCProfile(base)

	out, err := Encode(base, gm, meta, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if got := extractICCProfile(out); !bytes.Equal(got, original) {
		t.Errorf("source profile lost or altered: %d bytes in, %d out", len(original), len(got))
	}

	// And with no profile anywhere, none is invented.
	out, err = Encode(tinyJPEG(t, 64, 48), gm, meta, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if n := countMarkers(t, out, 0xE2, iccIdentifier); n != 0 {
		t.Errorf("%d ICC segments written for a file with no profile on either side", n)
	}
}

// An oversized profile has to surface as an encode error rather than being dropped quietly,
// because the caller asked for something the container cannot hold.
func TestEncodeRejectsAnOversizedProfile(t *testing.T) {
	gm, meta := sampleGainMap(16, 12)
	o := DefaultOptions()
	o.ICCProfile = syntheticProfile(iccMaxChunks*iccChunkMax + 1)
	if _, err := Encode(tinyJPEG(t, 32, 24), gm, meta, o); err == nil {
		t.Error("Encode accepted a profile that cannot be expressed in APP2 chunks")
	}
}
