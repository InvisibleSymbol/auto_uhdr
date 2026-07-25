package ultrahdr

import (
	"bytes"
	"image"
	"image/jpeg"
	"testing"

	"github.com/invis/arw2uhdr/internal/gainmap"
)

// A camera JPEG is not the bare tinyJPEG the other tests use: it leads with APP0 (JFIF),
// APP1 (Exif) and APP2 (ICC profile). Encode must slot its XMP and MPF in among those
// without disturbing them, and the result must still verify, extract and decode.
func TestRoundTripOnARealisticBase(t *testing.T) {
	const w, h = 64, 48
	base := realisticBase(t, w, h, false)
	gm, meta := sampleGainMap(16, 12)

	out, err := Encode(base, gm, meta, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(out); err != nil {
		t.Fatalf("Verify: %v", err)
	}

	// The base's own metadata survives, exactly once each.
	for _, want := range []struct {
		name   string
		marker byte
		prefix string
	}{
		{"JFIF APP0", 0xE0, "JFIF\x00"},
		{"Exif APP1", 0xE1, "Exif\x00\x00"},
		{"ICC APP2", 0xE2, "ICC_PROFILE\x00"},
	} {
		if n := countMarkers(t, out, want.marker, want.prefix); n != 1 {
			t.Errorf("%s count = %d, want 1", want.name, n)
		}
	}
	// ...and ours are there exactly once, the ICC APP2 not having been mistaken for MPF.
	if n := countMarkers(t, out, 0xE1, xmpHeader); n != 1 {
		t.Errorf("XMP APP1 count = %d, want 1", n)
	}
	if n := countMarkers(t, out, 0xE2, "MPF\x00"); n != 1 {
		t.Errorf("MPF APP2 count = %d, want 1", n)
	}

	// The primary is still a decodable JPEG of the original size.
	gmStart, gmSize, err := locateGainMap(out)
	if err != nil {
		t.Fatalf("locateGainMap: %v", err)
	}
	img, err := jpeg.Decode(bytes.NewReader(out[:gmStart]))
	if err != nil {
		t.Fatalf("primary does not decode: %v", err)
	}
	if got := img.Bounds().Size(); got.X != w || got.Y != h {
		t.Errorf("primary decoded %dx%d, want %dx%d", got.X, got.Y, w, h)
	}
	if gmStart+gmSize != len(out) {
		t.Errorf("gain map [%d,%d) does not end at the file end (%d)", gmStart, gmStart+gmSize, len(out))
	}

	extracted, err := ExtractGainMap(out)
	if err != nil {
		t.Fatalf("ExtractGainMap: %v", err)
	}
	gmImg, err := jpeg.Decode(bytes.NewReader(extracted))
	if err != nil {
		t.Fatalf("extracted gain map does not decode: %v", err)
	}
	if got := gmImg.Bounds().Size(); got.X != gm.W || got.Y != gm.H {
		t.Errorf("gain map decoded %dx%d, want %dx%d", got.X, got.Y, gm.W, gm.H)
	}
}

// Channels: 3 end to end — the RGB gain map must survive encoding as a colour JPEG with
// its channels in the right order, and be described by per-channel rdf:Seq metadata.
func TestRoundTripThreeChannelGainMap(t *testing.T) {
	const gw, gh = 24, 16
	want := [3]uint8{200, 100, 50}

	gm := &gainmap.GainMap{W: gw, H: gh, Channels: 3, Pix: make([]uint8, gw*gh*3)}
	for p := range gw * gh {
		gm.Pix[p*3], gm.Pix[p*3+1], gm.Pix[p*3+2] = want[0], want[1], want[2]
	}
	meta := gainmap.Metadata{
		MultiChannel: true,
		MinLog2:      [3]float64{0, 0, 0}, MaxLog2: [3]float64{1.5, 1.25, 1},
		Gamma: [3]float64{1, 1, 1}, CapacityMax: 1.5,
	}

	out, err := Encode(realisticBase(t, 48, 32, false), gm, meta, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(out); err != nil {
		t.Fatalf("Verify: %v", err)
	}

	extracted, err := ExtractGainMap(out)
	if err != nil {
		t.Fatalf("ExtractGainMap: %v", err)
	}
	if !bytes.Contains(extracted, []byte("<hdrgm:GainMapMax><rdf:Seq>")) {
		t.Error("3-channel gain map is not described by per-channel rdf:Seq metadata")
	}
	img, err := jpeg.Decode(bytes.NewReader(extracted))
	if err != nil {
		t.Fatalf("extracted gain map does not decode: %v", err)
	}
	if got := img.Bounds().Size(); got.X != gw || got.Y != gh {
		t.Fatalf("decoded %dx%d, want %dx%d", got.X, got.Y, gw, gh)
	}
	if _, gray := img.(*image.Gray); gray {
		t.Fatal("3-channel gain map was encoded as a greyscale JPEG")
	}
	// Interior pixel, away from any edge artefacts; q90 chroma subsampling costs a few LSB.
	r, g, b, _ := img.At(gw/2, gh/2).RGBA()
	got := [3]uint8{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8)}
	for c := range got {
		if d := int(got[c]) - int(want[c]); d > 4 || d < -4 {
			t.Errorf("channel %d = %d, want %d (+-4): channel order or encoding is wrong (got %v)",
				c, got[c], want[c], got)
		}
	}
}

// The single-channel path must still produce a greyscale JPEG.
func TestRoundTripSingleChannelGainMapStaysGrey(t *testing.T) {
	gm, meta := sampleGainMap(16, 12)
	out, err := Encode(realisticBase(t, 32, 24, false), gm, meta, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	extracted, err := ExtractGainMap(out)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(extracted))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := img.(*image.Gray); !ok {
		t.Errorf("single-channel gain map decoded as %T, want *image.Gray", img)
	}
	if bytes.Contains(extracted, []byte("<rdf:Seq>")) {
		t.Error("single-channel gain map carries per-channel rdf:Seq metadata")
	}
}
