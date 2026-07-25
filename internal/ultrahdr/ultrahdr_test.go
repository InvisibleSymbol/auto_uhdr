package ultrahdr

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"testing"

	"github.com/invis/arw2uhdr/internal/gainmap"
)

func tinyJPEG(t *testing.T, w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 4), uint8(y * 4), 128, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// isXMPSeg must key off the namespace sitting immediately after the APP1 length field,
// not off its presence anywhere in the segment: an Exif APP1 can embed a whole XMP packet
// in TIFF tag 0x02BC, and classifying that as XMP drops the camera's Exif with it.
func TestIsXMPSegMatchesOnlyTheXMPAPP1(t *testing.T) {
	if isXMPSeg(exifAPP1(true), 0xE1) {
		t.Error("Exif APP1 carrying an embedded XMP packet classified as an XMP segment")
	}
	if !isXMPSeg(app1XMP("<x/>"), 0xE1) {
		t.Error("a real XMP APP1 was not recognised")
	}
	if isXMPSeg(app1XMP("<x/>"), 0xE2) {
		t.Error("XMP payload under a non-APP1 marker was recognised")
	}
	if isXMPSeg([]byte{0xFF, 0xE1, 0x00, 0x02}, 0xE1) {
		t.Error("empty APP1 recognised as XMP (short-segment bounds check)")
	}
}

// End to end: the Exif block of a base whose Exif embeds XMP must survive Encode.
func TestEncodeKeepsExifThatEmbedsXMP(t *testing.T) {
	base := realisticBase(t, 32, 24, true)
	gm, meta := sampleGainMap(8, 6, 1)
	out, err := Encode(base, gm, meta, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if n := countMarkers(t, out, 0xE1, "Exif\x00\x00"); n != 1 {
		t.Errorf("Exif APP1 count = %d, want 1 (the camera's Exif was dropped)", n)
	}
	if !bytes.Contains(out, []byte("SONY ILCE-7M4")) {
		t.Error("Exif Make tag missing from the encoded primary")
	}
	if n := countMarkers(t, out, 0xE1, xmpHeader); n != 1 {
		t.Errorf("XMP APP1 count = %d, want exactly 1 (ours)", n)
	}
}

// The primary image ends at its own EOI. Bytes that follow it in the input — an already
// appended gain map, an appended thumbnail, an editor's scratch data — are not part of the
// image being encoded and must not be copied into the declared primary.
func TestEncodeTruncatesTrailingDataAtEOI(t *testing.T) {
	trailer := []byte("TRAILING-JUNK-NOT-PART-OF-THE-IMAGE")
	base, decoy, _ := multiScanJPEG(trailer)
	gm, meta := sampleGainMap(8, 6, 1)
	out, err := Encode(base, gm, meta, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	gmStart, _, err := locateGainMap(out)
	if err != nil {
		t.Fatalf("locateGainMap on the encoded file: %v", err)
	}
	primary := out[:gmStart]
	if len(primary) < 2 || primary[len(primary)-2] != 0xFF || primary[len(primary)-1] != 0xD9 {
		t.Errorf("primary does not end at an EOI (last two bytes %X)", primary[len(primary)-2:])
	}
	if bytes.Contains(primary, trailer) {
		t.Errorf("trailing data after the base's EOI was folded into the primary image")
	}
	// The decoy FF D9 lives inside a COM segment between two scans; a scanner that walks
	// segment lengths keeps it, a naive search for FF D9 would have truncated there.
	if !bytes.Contains(primary, decoy) {
		t.Error("primary was truncated at the decoy FF D9 inside a COM segment")
	}
}

// Re-encoding an already-Ultra-HDR file must drop the old XMP/MPF *and* the gain map that
// was appended after the base's EOI, instead of declaring it part of the new primary.
func TestReEncodeDropsThePreviousGainMap(t *testing.T) {
	once := sampleUltraHDR(t)
	oldStart, oldSize, err := locateGainMap(once)
	if err != nil {
		t.Fatal(err)
	}
	oldGM := bytes.Clone(once[oldStart : oldStart+oldSize])

	gm, meta := sampleGainMap(8, 8, 1)
	twice, err := Encode(once, gm, meta, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	newStart, newSize, err := locateGainMap(twice)
	if err != nil {
		t.Fatalf("locateGainMap on the re-encoded file: %v", err)
	}
	primary := twice[:newStart]
	if primary[len(primary)-2] != 0xFF || primary[len(primary)-1] != 0xD9 {
		t.Errorf("re-encoded primary does not end at an EOI (last two bytes %X)", primary[len(primary)-2:])
	}
	if bytes.Contains(primary, oldGM) {
		t.Errorf("the previous gain map (%d bytes) is still inside the declared primary (%d bytes)",
			len(oldGM), len(primary))
	}
	if newStart+newSize != len(twice) {
		t.Errorf("MPF image-2 %d+%d != file length %d", newStart, newSize, len(twice))
	}
}

func TestEncodeStructure(t *testing.T) {
	base := tinyJPEG(t, 64, 48)
	gm := &gainmap.GainMap{W: 16, H: 12, Channels: 1, Pix: make([]uint8, 16*12)}
	for i := range gm.Pix {
		gm.Pix[i] = uint8(i % 256)
	}
	meta := gainmap.Metadata{
		MinLog2: [3]float64{0, 0, 0}, MaxLog2: [3]float64{1.5, 1.5, 1.5},
		Gamma: [3]float64{1, 1, 1}, OffsetSDR: [3]float64{0.015625, 0.015625, 0.015625},
		OffsetHDR: [3]float64{0.015625, 0.015625, 0.015625}, CapacityMax: 1.5,
	}
	out, err := Encode(base, gm, meta, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if out[0] != 0xFF || out[1] != 0xD8 {
		t.Fatal("output not a JPEG")
	}
	// must contain our GContainer XMP and MPF, and the hdrgm metadata.
	for _, want := range [][]byte{
		[]byte("http://ns.google.com/photos/1.0/container/"),
		[]byte("hdrgm:Version"),
		[]byte("MPF\x00"),
		[]byte("GainMapMax"),
	} {
		if !bytes.Contains(out, want) {
			t.Errorf("output missing %q", want)
		}
	}
	// Parse the MPF and assert image-2 offset points at the appended gain map's SOI.
	mid := bytes.Index(out, []byte("MPF\x00"))
	endian := mid + 4
	// MP entries live at endian+50 (see buildMPF layout); image1 offset field at +50+16+8.
	off1 := binary.BigEndian.Uint32(out[endian+50+16+8:])
	size1 := binary.BigEndian.Uint32(out[endian+50+16+4:])
	gmAbs := endian + int(off1)
	if gmAbs >= len(out) || out[gmAbs] != 0xFF || out[gmAbs+1] != 0xD8 {
		t.Fatalf("MPF image-2 offset %d does not point at a SOI", gmAbs)
	}
	if gmAbs+int(size1) != len(out) {
		t.Errorf("MPF image-2 size %d + offset != file end (%d vs %d)", size1, gmAbs+int(size1), len(out))
	}
	// image-1 size must equal the primary length (offset of the gain map).
	size0 := binary.BigEndian.Uint32(out[endian+50+4:])
	if int(size0) != gmAbs {
		t.Errorf("MPF image-1 size %d != primary length %d", size0, gmAbs)
	}
}
