package ultrahdr

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

// A file written by another tool is still an Ultra HDR file: the MP Index IFD may be
// little-endian and may carry vendor tags that push the MP Entry data away from the
// endian+50 this package's own writer happens to produce.
func TestLocateGainMapReadsThirdPartyMPF(t *testing.T) {
	for _, tc := range []struct {
		name      string
		bo        binary.ByteOrder
		extraTags int
	}{
		{"big-endian/3 tags", binary.BigEndian, 0},
		{"big-endian/5 tags", binary.BigEndian, 2},
		{"little-endian/3 tags", binary.LittleEndian, 0},
		{"little-endian/5 tags", binary.LittleEndian, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, wantStart, wantSize := thirdPartyUHDR(t, tc.bo, tc.extraTags, 2)
			start, size, err := locateGainMap(file)
			if err != nil {
				t.Fatalf("locateGainMap: %v (want start=%d size=%d)", err, wantStart, wantSize)
			}
			if start != wantStart || size != wantSize {
				t.Errorf("got start=%d size=%d, want start=%d size=%d", start, size, wantStart, wantSize)
			}
			gm, err := ExtractGainMap(file)
			if err != nil {
				t.Fatalf("ExtractGainMap: %v", err)
			}
			if !bytes.Equal(gm, file[wantStart:wantStart+wantSize]) {
				t.Error("extracted bytes are not the appended second image")
			}
		})
	}
}

// "MPF\0" bytes outside an APP2 segment must not be mistaken for an MPF index. The
// fixtures have no MPF APP2 at all, so the only correct answer is a refusal.
func TestLocateGainMapIgnoresMPFBytesOutsideAPP2(t *testing.T) {
	for _, tc := range []struct {
		name   string
		inScan bool
	}{
		{"decoy in a COM segment", false},
		{"decoy in entropy-coded data", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := decoyMPF(t, tc.inScan)
			if !bytes.Contains(file, []byte("MPF\x00")) {
				t.Fatal("fixture does not contain the decoy")
			}
			start, size, err := locateGainMap(file)
			if err == nil {
				t.Fatalf("located a gain map at [%d,%d) in a file with no MPF APP2 segment", start, start+size)
			}
			if !strings.Contains(err.Error(), "missing MPF APP2 segment") {
				t.Errorf("error = %q, want it to report the missing MPF APP2 segment", err)
			}
		})
	}
}

// The MP Entry data must live inside the APP2 segment that declares it. Here the segment
// length field ends before the entries, while the bytes beyond it still exist in the file.
func TestLocateGainMapBoundsMPEntriesToTheSegment(t *testing.T) {
	file, _, _ := thirdPartyUHDR(t, binary.BigEndian, 0, 2)
	// APP2 length field is at offset 4 (SOI + FFE2); shrink it to end after the IFD.
	const shrunk = 2 + 4 + 8 + 2 + 3*12 + 4
	binary.BigEndian.PutUint16(file[4:], shrunk)
	start, size, err := locateGainMap(file)
	if err == nil {
		t.Fatalf("read MP entries from outside the declared segment: start=%d size=%d", start, size)
	}
	if !strings.Contains(err.Error(), "outside the") {
		t.Errorf("error = %q, want an out-of-segment report", err)
	}
}

// NumberOfImages is part of the index and must be honoured: a one-image MPF has no gain
// map, whatever stale entry bytes follow it.
func TestLocateGainMapHonoursNumberOfImages(t *testing.T) {
	file, _, _ := thirdPartyUHDR(t, binary.BigEndian, 0, 1)
	start, size, err := locateGainMap(file)
	if err == nil {
		t.Fatalf("found a second image at [%d,%d) although NumberOfImages is 1", start, start+size)
	}
	if !strings.Contains(err.Error(), "declares 1 image") {
		t.Errorf("error = %q, want it to cite the declared image count", err)
	}
}

func TestParseMPIndexRejectsMalformedIndexes(t *testing.T) {
	good := buildMPFSeg(binary.BigEndian, []mpImage{{}, {}}, 0, 2)
	mpOf := func(seg []byte) []byte { return seg[8:] } // strip FFE2, length, "MPF\0"

	tests := []struct {
		name string
		mut  func(mp []byte)
		want string
	}{
		{"bad endian field", func(mp []byte) { copy(mp, "XX") }, "endian"},
		{"bad TIFF magic", func(mp []byte) { binary.BigEndian.PutUint16(mp[2:], 0x1234) }, "magic"},
		{"IFD offset past the segment", func(mp []byte) { binary.BigEndian.PutUint32(mp[4:], 9999) }, "outside"},
		{"tag count overruns the segment", func(mp []byte) { binary.BigEndian.PutUint16(mp[8:], 4000) }, "overruns"},
		{"MP entry data past the segment", func(mp []byte) { binary.BigEndian.PutUint32(mp[8+2+24+8:], 9000) }, "outside"},
		{"MP entry size not a multiple of 16", func(mp []byte) { binary.BigEndian.PutUint32(mp[8+2+24+4:], 33) }, "multiple of 16"},
		{"no MP entry tag", func(mp []byte) { binary.BigEndian.PutUint16(mp[8+2+24:], 0xB009) }, "no MP Entry tag"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			seg := bytes.Clone(good)
			tc.mut(mpOf(seg))
			entries, err := parseMPIndex(mpOf(seg))
			if err == nil {
				t.Fatalf("accepted a malformed index, returning %d entries", len(entries))
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to mention %q", err, tc.want)
			}
		})
	}

	// The unmutated fixture must still parse, or the mutations prove nothing.
	entries, err := parseMPIndex(mpOf(good))
	if err != nil || len(entries) != 2 {
		t.Fatalf("control: parseMPIndex(good) = %d entries, %v; want 2, nil", len(entries), err)
	}
}

// The segment this package writes must be readable by the parser this package ships.
func TestBuildMPFRoundTripsThroughParseMPIndex(t *testing.T) {
	seg, f := buildMPF()
	putU32BE(seg, f.size0Off, 1000)
	putU32BE(seg, f.off0Off, 0)
	putU32BE(seg, f.size1Off, 250)
	putU32BE(seg, f.off1Off, 1000-uint32(f.endianOff))
	entries, err := parseMPIndex(seg[f.endianOff:])
	if err != nil {
		t.Fatalf("parseMPIndex on our own segment: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	if entries[0].size != 1000 || entries[0].offset != 0 {
		t.Errorf("entry 0 = %+v, want size 1000 offset 0", entries[0])
	}
	if entries[1].size != 250 || entries[1].offset != 1000-uint32(f.endianOff) {
		t.Errorf("entry 1 = %+v, want size 250 offset %d", entries[1], 1000-f.endianOff)
	}
}

func TestFindMPFSegmentStopsAtTheScan(t *testing.T) {
	if _, _, err := findMPFSegment(tinyJPEG(t, 16, 16)); err == nil {
		t.Error("found an MPF segment in a plain JPEG")
	}
	if _, _, err := findMPFSegment([]byte{0xFF, 0xD8, 0xFF, 0xE2, 0x00, 0x40, 'M', 'P', 'F', 0}); err == nil {
		t.Error("accepted an APP2 segment whose declared length runs past the data")
	}
}
