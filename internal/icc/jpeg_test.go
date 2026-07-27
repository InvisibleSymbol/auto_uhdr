package icc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"testing"

	"github.com/invis/arw2uhdr/internal/color"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// embedded_single.jpg was written by libjpeg via Pillow with the littleCMS profile
// attached. Testing against a JPEG this package did not write is the point: the
// APP2 chunking convention is a convention, and the only way to know it is being
// read the way writers write it is to read one of theirs.
func TestExtractProfileFromSingleSegmentJPEG(t *testing.T) {
	jpg := readFixture(t, "embedded_single.jpg")
	got, err := ExtractProfile(jpg)
	if err != nil {
		t.Fatalf("ExtractProfile: %v", err)
	}
	want := lcmsProfile(t)
	if !bytes.Equal(got, want) {
		t.Fatalf("extracted %d bytes, want the %d-byte source profile", len(got), len(want))
	}
	id, _, err := IdentifyBytes(got)
	if err != nil || id.Space != color.SRGB {
		t.Errorf("extracted profile identified as %v (%v)", id.Space, err)
	}
}

// A profile larger than one APP2 segment is split across several. Reassembly is the
// part that is easy to get subtly wrong — off-by-one on the 1-based chunk number,
// or dropping the two header bytes — and a mistake there yields a profile that
// still parses but has the wrong bytes in the middle.
func TestExtractProfileFromMultiSegmentJPEG(t *testing.T) {
	jpg := readFixture(t, "embedded_multi.jpg")
	got, err := ExtractProfile(jpg)
	if err != nil {
		t.Fatalf("ExtractProfile: %v", err)
	}
	// Prove the fixture really is chunked, so the test cannot silently become a
	// duplicate of the single-segment one.
	if n := countICCSegments(jpg); n < 2 {
		t.Fatalf("fixture has %d APP2 ICC segments; it is not exercising reassembly", n)
	} else {
		t.Logf("reassembled %d bytes from %d APP2 segments", len(got), n)
	}
	p, err := Parse(got)
	if err != nil {
		t.Fatalf("reassembled profile does not parse: %v", err)
	}
	if int(p.Header.Size) != len(got) {
		t.Errorf("reassembled %d bytes, profile declares %d", len(got), p.Header.Size)
	}
	// The profile ID is an MD5 over the whole file, so a single wrong or
	// misordered byte anywhere in the reassembly fails this.
	ok, present := p.CheckID()
	if !present {
		t.Fatal("fixture profile has no ID to check the reassembly against")
	}
	if !ok {
		t.Error("reassembled profile's MD5 ID does not match its contents: the chunks were joined wrongly")
	}
	id := p.Identify()
	if id.Space != color.SRGB || id.Confidence != Exact {
		t.Errorf("reassembled profile identified as %v (%v)", id.Space, id.Confidence)
	}
}

func countICCSegments(jpg []byte) int {
	segs, _ := scanSegments(jpg)
	n := 0
	for _, s := range segs {
		if s.marker == markerAPP2 && len(s.body) >= len(iccMarker) && string(s.body[:len(iccMarker)]) == iccMarker {
			n++
		}
	}
	return n
}

func TestExtractProfileReportsAbsenceDistinctly(t *testing.T) {
	// A real camera JPEG: no ICC profile, but plenty of other APP segments.
	jpg := readFixture(t, "sony_exif_srgb.jpg")
	if _, err := ExtractProfile(jpg); !errors.Is(err, ErrNoProfile) {
		t.Errorf("ExtractProfile on a profile-less JPEG = %v, want ErrNoProfile", err)
	}
	if _, err := ExtractProfile([]byte{0xff, 0xd8, 0xff, 0xd9}); !errors.Is(err, ErrNoProfile) {
		t.Errorf("ExtractProfile on an empty JPEG = %v, want ErrNoProfile", err)
	}
	if _, err := ExtractProfile(nil); !errors.Is(err, ErrNoProfile) {
		t.Errorf("ExtractProfile(nil) = %v, want ErrNoProfile", err)
	}
}

// Chunks must be joined by their declared number, not their position, and a set
// that does not form 1..N must be refused rather than silently concatenated into a
// profile that parses but is wrong.
func TestChunkReassemblyIsByNumberAndValidated(t *testing.T) {
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	third := len(payload) / 3

	build := func(chunks [][3]any) []byte {
		var out bytes.Buffer
		out.Write([]byte{0xff, markerSOI})
		for _, c := range chunks {
			n, total, data := c[0].(int), c[1].(int), c[2].([]byte)
			body := append([]byte(iccMarker), byte(n), byte(total))
			body = append(body, data...)
			out.Write([]byte{0xff, markerAPP2})
			_ = binary.Write(&out, binary.BigEndian, uint16(len(body)+2))
			out.Write(body)
		}
		out.Write([]byte{0xff, markerSOS, 0x00, 0x02})
		return out.Bytes()
	}
	a, b, c := payload[:third], payload[third:2*third], payload[2*third:]

	t.Run("out of order", func(t *testing.T) {
		got, err := ExtractProfile(build([][3]any{{3, 3, c}, {1, 3, a}, {2, 3, b}}))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, payload) {
			t.Errorf("got %q, want %q: chunks were joined in file order, not chunk order", got, payload)
		}
	})
	t.Run("in order", func(t *testing.T) {
		got, err := ExtractProfile(build([][3]any{{1, 3, a}, {2, 3, b}, {3, 3, c}}))
		if err != nil || !bytes.Equal(got, payload) {
			t.Errorf("got %q, %v", got, err)
		}
	})
	for name, chunks := range map[string][][3]any{
		"missing chunk":         {{1, 3, a}, {3, 3, c}},
		"duplicate chunk":       {{1, 3, a}, {1, 3, a}, {3, 3, c}},
		"disagreeing totals":    {{1, 3, a}, {2, 4, b}, {3, 3, c}},
		"chunk number zero":     {{0, 2, a}, {2, 2, b}},
		"chunk number too high": {{1, 2, a}, {3, 2, b}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ExtractProfile(build(chunks))
			if !errors.Is(err, ErrMalformed) {
				t.Errorf("got %q, %v; want an ErrMalformed", got, err)
			}
		})
	}
	t.Run("single chunk with total zero", func(t *testing.T) {
		// Some writers emit 0 rather than 1 for a one-chunk profile. Refusing
		// that would fail on real files for no benefit.
		got, err := ExtractProfile(build([][3]any{{1, 0, payload}}))
		if err != nil || !bytes.Equal(got, payload) {
			t.Errorf("got %q, %v", got, err)
		}
	})
}

// Segment walking must not be confused by an APP2 that is not ours, by the fill
// bytes that may precede a marker, or by standalone markers with no length field.
func TestSegmentScanHandlesRealWorldStructure(t *testing.T) {
	jpg := readFixture(t, "sony_exif_srgb.jpg")
	segs, err := scanSegments(jpg)
	if err != nil {
		t.Fatalf("scanSegments on a real camera JPEG: %v", err)
	}
	var app1, app2 int
	for _, s := range segs {
		switch s.marker {
		case markerAPP1:
			app1++
		case markerAPP2:
			app2++
		}
	}
	if app1 == 0 {
		t.Error("no APP1 found in a JPEG that has EXIF")
	}
	t.Logf("real camera JPEG: %d segments, %d APP1, %d APP2", len(segs), app1, app2)

	// An APP2 belonging to something else (Sony writes an MPF one) must not be
	// mistaken for an ICC chunk.
	var mpf bytes.Buffer
	mpf.Write([]byte{0xff, markerSOI, 0xff, markerAPP2, 0x00, 0x0a})
	mpf.WriteString("MPF\x00II*\x00")
	mpf.Write([]byte{0xff, markerSOS, 0x00, 0x02})
	if _, err := ExtractProfile(mpf.Bytes()); !errors.Is(err, ErrNoProfile) {
		t.Errorf("an MPF APP2 was mistaken for an ICC one: %v", err)
	}
}

func TestMalformedJPEGsAreRejectedNotPanicked(t *testing.T) {
	for name, in := range map[string][]byte{
		"empty":          nil,
		"not a jpeg":     []byte("GIF89a"),
		"soi only":       {0xff, 0xd8},
		"truncated len":  {0xff, 0xd8, 0xff, 0xe2, 0x00},
		"length too big": {0xff, 0xd8, 0xff, 0xe2, 0x7f, 0xff, 0x00},
		"length below 2": {0xff, 0xd8, 0xff, 0xe2, 0x00, 0x01, 0x00},
		"desynced":       {0xff, 0xd8, 0x00, 0x00, 0x00, 0x00},
	} {
		t.Run(name, func(t *testing.T) {
			_, _ = ExtractProfile(in)
			_ = ExtractEXIF(in)
			if id := IdentifyJPEG(in); id.OK() {
				t.Errorf("garbage identified as %v", id)
			}
		})
	}
	// Truncating a real JPEG at every prefix length must never panic.
	jpg := readFixture(t, "embedded_multi.jpg")
	for n := 0; n < len(jpg); n += 97 {
		_, _ = ExtractProfile(jpg[:n])
		_ = ExtractEXIF(jpg[:n])
		_ = IdentifyJPEG(jpg[:n])
	}
}

// The waterfall: an embedded profile wins, EXIF is the fallback, and neither means
// unknown rather than sRGB.
func TestIdentifyJPEGPrefersTheProfileThenEXIF(t *testing.T) {
	withICC := readFixture(t, "embedded_single.jpg")
	id := IdentifyJPEG(withICC)
	if id.Space != color.SRGB || id.Confidence != Exact {
		t.Errorf("JPEG with an ICC profile gave %v (%v), want measured sRGB\n%s", id.Space, id.Confidence, id)
	}

	withEXIF := readFixture(t, "sony_exif_srgb.jpg")
	id = IdentifyJPEG(withEXIF)
	if id.Space != color.SRGB || id.Confidence != Named {
		t.Errorf("camera JPEG gave %v (%v), want sRGB at named confidence\n%s", id.Space, id.Confidence, id)
	}
	t.Logf("real Sony JPEG: %s", id)

	bare := []byte{0xff, 0xd8, 0xff, 0xda, 0x00, 0x02}
	id = IdentifyJPEG(bare)
	if id.OK() {
		t.Errorf("a JPEG with no colour information identified as %v; it must be unknown\n%s", id.Space, id)
	}
	if len(id.Evidence) == 0 {
		t.Error("unknown verdict carries no evidence")
	}
}
