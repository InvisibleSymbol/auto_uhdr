package ultrahdr

import (
	"bytes"
	"encoding/binary"
	"image/jpeg"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/invis/arw2uhdr/internal/gainmap"
)

// sampleGainMap returns a small single-channel gain map with matching metadata. The
// multi-channel path is exercised by TestRoundTripThreeChannelGainMap, which needs
// per-channel constants of its own.
func sampleGainMap(w, h int) (*gainmap.GainMap, gainmap.Metadata) {
	gm := &gainmap.GainMap{W: w, H: h, Channels: 1, Pix: make([]uint8, w*h)}
	for i := range gm.Pix {
		gm.Pix[i] = uint8(i % 256)
	}
	meta := gainmap.Metadata{
		MaxLog2: [3]float64{1.5, 1.5, 1.5}, Gamma: [3]float64{1, 1, 1},
		OffsetSDR: [3]float64{0.015625, 0.015625, 0.015625},
		OffsetHDR: [3]float64{0.015625, 0.015625, 0.015625}, CapacityMax: 1.5,
	}
	return gm, meta
}

// This file holds byte-level fixture builders shared by the package's tests: realistic
// camera-shaped JPEG segments and hand-assembled MPF indexes.

// jfifAPP0 returns the APP0 JFIF segment every camera JPEG starts with.
func jfifAPP0() []byte {
	return []byte{
		0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00,
		0x01, 0x02, // version 1.02
		0x00,       // density units: none
		0x00, 0x01, // Xdensity
		0x00, 0x01, // Ydensity
		0x00, 0x00, // no thumbnail
	}
}

// exifAPP1 returns an APP1 "Exif\0\0" segment whose TIFF IFD0 carries a Make tag. When
// withXMP is set it also carries an XMP packet in TIFF tag 0x02BC, which is how Adobe
// tools stash XMP inside Exif — the segment is still Exif and must not be treated as an
// XMP APP1.
func exifAPP1(withXMP bool) []byte {
	xmp := xpacketHi + `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF ` +
		`xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">` +
		`<rdf:Description rdf:about="" xmlns:xmp="http://ns.adobe.com/xap/1.0/" ` +
		`xmp:CreatorTool="fixture"/></rdf:RDF></x:xmpmeta>` + xpacketLo
	if !withXMP {
		xmp = ""
	}
	const make0 = "SONY ILCE-7M4\x00"
	// IFD0: 2 entries (12 bytes each) at offset 8, then the 4-byte next-IFD pointer.
	dataOff0 := 8 + 2 + 2*12 + 4
	dataOff1 := dataOff0 + len(make0)
	tiff := make([]byte, dataOff1+len(xmp))
	copy(tiff, "MM")
	binary.BigEndian.PutUint16(tiff[2:], 0x002A)
	binary.BigEndian.PutUint32(tiff[4:], 8)
	binary.BigEndian.PutUint16(tiff[8:], 2)
	binary.BigEndian.PutUint16(tiff[10:], 0x010F) // Make
	binary.BigEndian.PutUint16(tiff[12:], 2)      // ASCII
	binary.BigEndian.PutUint32(tiff[14:], uint32(len(make0)))
	binary.BigEndian.PutUint32(tiff[18:], uint32(dataOff0))
	binary.BigEndian.PutUint16(tiff[22:], 0x02BC) // XMP
	binary.BigEndian.PutUint16(tiff[24:], 1)      // BYTE
	binary.BigEndian.PutUint32(tiff[26:], uint32(len(xmp)))
	binary.BigEndian.PutUint32(tiff[30:], uint32(dataOff1))
	binary.BigEndian.PutUint32(tiff[34:], 0) // next IFD
	copy(tiff[dataOff0:], make0)
	copy(tiff[dataOff1:], xmp)

	payload := append([]byte("Exif\x00\x00"), tiff...)
	return markerSeg(0xE1, payload)
}

// iccAPP2 returns a single-chunk APP2 ICC_PROFILE segment.
func iccAPP2() []byte {
	prof := make([]byte, 128)
	copy(prof[4:], "ADBEmntrRGB XYZ ") // enough of a header to be recognisable
	binary.BigEndian.PutUint32(prof, uint32(len(prof)))
	payload := append([]byte("ICC_PROFILE\x00"), 1, 1) // chunk 1 of 1
	return markerSeg(0xE2, append(payload, prof...))
}

// markerSeg wraps a payload in an FFxx marker segment with the 2-byte length field.
func markerSeg(marker byte, payload []byte) []byte {
	seg := make([]byte, 0, 4+len(payload))
	seg = append(seg, 0xFF, marker)
	seg = append(seg, byte((len(payload)+2)>>8), byte(len(payload)+2))
	return append(seg, payload...)
}

// realisticBase returns a camera-shaped base JPEG: APP0 (JFIF) + APP1 (Exif) +
// APP2 (ICC profile) ahead of the tables and the scan.
func realisticBase(t *testing.T, w, h int, exifXMP bool) []byte {
	t.Helper()
	body := tinyJPEG(t, w, h)
	out := make([]byte, 0, len(body)+512)
	out = append(out, 0xFF, 0xD8)
	out = append(out, jfifAPP0()...)
	out = append(out, exifAPP1(exifXMP)...)
	out = append(out, iccAPP2()...)
	out = append(out, body[2:]...)
	return out
}

// multiScanJPEG returns a structurally valid multi-scan (progressive-shaped) JPEG whose
// entropy-coded data contains stuffed FF 00 bytes and restart markers, and whose second
// scan is preceded by a COM segment carrying a decoy FF D9 in its payload. Anything after
// the real EOI is trailing data that does not belong to the image.
//
// It is deliberately not decodable: the point is the marker structure, not the pixels.
func multiScanJPEG(trailer []byte) (file []byte, decoy []byte, realEOI int) {
	decoy = []byte("COM-with-decoy-EOI\xFF\xD9-inside")
	entropy := []byte{
		0x12, 0x34, 0xFF, 0x00, 0x56, // stuffed FF data byte
		0xFF, 0xD0, 0x78, 0x9A, // RST0
		0xFF, 0xD7, 0xBC, // RST7
		0xFF, 0x00, 0xFF, 0x00,
	}
	out := []byte{0xFF, 0xD8}
	out = append(out, jfifAPP0()...)
	out = append(out, markerSeg(0xDB, []byte{0x00, 0x11, 0x22})...) // DQT
	out = append(out, markerSeg(0xC0, []byte{0x08, 0x00, 0x10})...) // SOF0
	out = append(out, markerSeg(0xDA, []byte{0x01, 0x00, 0x00})...) // SOS #1
	out = append(out, entropy...)
	out = append(out, markerSeg(0xFE, decoy)...)                    // COM between scans
	out = append(out, markerSeg(0xC4, []byte{0x00, 0x01})...)       // DHT between scans
	out = append(out, markerSeg(0xDA, []byte{0x01, 0x00, 0x00})...) // SOS #2
	out = append(out, entropy...)
	realEOI = len(out)
	out = append(out, 0xFF, 0xD9)
	out = append(out, trailer...)
	return out, decoy, realEOI
}

// ---- MPF fixtures ----
type mpImage struct{ attr, size, offset uint32 }

// buildMPFSeg assembles an MPF APP2 segment the way another vendor might: a chosen byte
// order, and extraTags dummy MP Index IFD tags placed before the MP Entry tag so the MP
// Entry value does NOT land at the endian+50 this package's own writer happens to use.
func buildMPFSeg(bo binary.ByteOrder, imgs []mpImage, extraTags int, numImagesDecl uint32) []byte {
	nEntries := 3 + extraTags
	ifdOff := 8                             // relative to endian
	dataOff := ifdOff + 2 + nEntries*12 + 4 // MP Entry value data, relative to endian
	endianLen := dataOff + 16*len(imgs)     // payload after "MPF\0"
	payload := make([]byte, 4+endianLen)    // "MPF\0" + endian block
	copy(payload, "MPF\x00")
	e := payload[4:] // e[0] == MP Endian field

	if bo == binary.BigEndian {
		copy(e, "MM")
	} else {
		copy(e, "II")
	}
	bo.PutUint16(e[2:], 0x002A)
	bo.PutUint32(e[4:], uint32(ifdOff))

	bo.PutUint16(e[ifdOff:], uint16(nEntries))
	p := ifdOff + 2
	put := func(tag, typ uint16, count uint32, val []byte) {
		bo.PutUint16(e[p:], tag)
		bo.PutUint16(e[p+2:], typ)
		bo.PutUint32(e[p+4:], count)
		copy(e[p+8:p+12], val)
		p += 12
	}
	u32 := func(v uint32) []byte { b := make([]byte, 4); bo.PutUint32(b, v); return b }

	put(0xB000, 7, 4, []byte("0100"))     // MPFVersion
	put(0xB001, 4, 1, u32(numImagesDecl)) // NumberOfImages
	for i := 0; i < extraTags; i++ {      // vendor padding tags before MP Entry
		put(0xB003+uint16(i), 7, 4, []byte{0, 0, 0, 0})
	}
	put(0xB002, 7, uint32(16*len(imgs)), u32(uint32(dataOff))) // MP Entry
	bo.PutUint32(e[p:], 0)                                     // next IFD

	for i, im := range imgs {
		q := dataOff + 16*i
		bo.PutUint32(e[q:], im.attr)
		bo.PutUint32(e[q+4:], im.size)
		bo.PutUint32(e[q+8:], im.offset)
	}

	seg := make([]byte, 0, 4+len(payload))
	seg = append(seg, 0xFF, 0xE2)
	seg = append(seg, byte((len(payload)+2)>>8), byte(len(payload)+2))
	seg = append(seg, payload...)
	return seg
}

// thirdPartyUHDR builds a two-image container: base JPEG with an MPF APP2 inserted right
// after SOI, and a second JPEG appended. Returns the file and the true gain-map range.
func thirdPartyUHDR(t *testing.T, bo binary.ByteOrder, extraTags int, numImagesDecl uint32) (file []byte, gmStart, gmSize int) {
	t.Helper()
	base := tinyJPEG(t, 32, 24)
	gmJPEG := tinyJPEG(t, 8, 8)

	probe := buildMPFSeg(bo, []mpImage{{}, {}}, extraTags, numImagesDecl)
	endianAbs := 2 + 8 // SOI + (marker+len+"MPF\0")
	primaryLen := 2 + len(probe) + len(base) - 2
	gmStart = primaryLen
	gmSize = len(gmJPEG)

	seg := buildMPFSeg(bo, []mpImage{
		{attr: 0x20030000, size: uint32(primaryLen), offset: 0},
		{attr: 0, size: uint32(gmSize), offset: uint32(gmStart - endianAbs)},
	}, extraTags, numImagesDecl)

	out := make([]byte, 0, primaryLen+gmSize)
	out = append(out, 0xFF, 0xD8)
	out = append(out, seg...)
	out = append(out, base[2:]...)
	if len(out) != primaryLen {
		t.Fatalf("fixture arithmetic wrong: %d != %d", len(out), primaryLen)
	}
	out = append(out, gmJPEG...)
	return out, gmStart, gmSize
}

// decoyMPF returns a JPEG with NO MPF APP2 segment anywhere, carrying a decoy "MPF\0"
// blob where a whole-file byte search finds it: either inside a COM segment or inside the
// entropy-coded scan data. The blob is laid out exactly the way a locator that hardcodes
// the MP Entry at endian+50 expects, and its size/offset words point at a thumbnail
// appended after the EOI — so such a locator reports a gain map in a file that has none.
func decoyMPF(t *testing.T, inScan bool) []byte {
	t.Helper()
	thumb := tinyJPEG(t, 8, 8)

	// "MPF\0" + MP Endian field + 50 bytes to the MP Entry + two 16-byte entries.
	blob := make([]byte, 4+50+32)
	copy(blob, "MPF\x00")
	copy(blob[4:], "MM")
	binary.BigEndian.PutUint16(blob[6:], 0x002A)
	binary.BigEndian.PutUint32(blob[8:], 8)

	entropy := []byte{0x12, 0x34, 0xFF, 0x00, 0x56, 0x78}
	out := []byte{0xFF, 0xD8}
	out = append(out, jfifAPP0()...)
	if !inScan {
		out = append(out, markerSeg(0xFE, blob)...) // COM before the tables
	}
	out = append(out, markerSeg(0xDB, []byte{0x00, 0x11, 0x22})...) // DQT
	out = append(out, markerSeg(0xC0, []byte{0x08, 0x00, 0x10})...) // SOF0
	out = append(out, markerSeg(0xDA, []byte{0x01, 0x00, 0x00})...) // SOS
	out = append(out, entropy...)
	blobAbs := len(out)
	if inScan {
		out = append(out, blob...) // decoy in the entropy-coded data
	} else {
		blobAbs = bytes.Index(out, []byte("MPF\x00"))
	}
	out = append(out, entropy...)
	out = append(out, 0xFF, 0xD9)

	// Patch the decoy so it points at the thumbnail we are about to append.
	endianAbs := blobAbs + 4
	binary.BigEndian.PutUint32(out[blobAbs+4+50+16+4:], uint32(len(thumb)))
	binary.BigEndian.PutUint32(out[blobAbs+4+50+16+8:], uint32(len(out)-endianAbs))
	return append(out, thumb...)
}

// ---- real camera data ----

// sampleARWPreview returns a real camera JPEG: the full-size preview image Sony embeds in
// an ARW, followed by trail bytes of the raw file that really do follow it on disk. That
// trailer is the honest version of "data after the base's EOI" — no synthetic marker, just
// the next thing in the file — and the preview itself carries thousands of stuffed FF 00
// bytes of genuine entropy-coded data for the scan walker to cross.
//
// The test skips if the samples are absent. Only the SOI is located here, by asking
// image/jpeg for the header dimensions of each candidate; where the preview *ends* is
// deliberately not computed, because that is the thing under test.
func sampleARWPreview(t *testing.T, trail int) (base []byte, name string) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "..", "..", "samples", "*.ARW"))
	if err != nil || len(paths) == 0 {
		t.Skip("no sample ARW files present")
	}
	sort.Strings(paths)
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for i := 0; i+3 < len(data); {
			j := bytes.Index(data[i:], []byte{0xFF, 0xD8, 0xFF})
			if j < 0 {
				break
			}
			soi := i + j
			// A JPEG whose header decodes at preview size, not the 160x120 thumbnail.
			if cfg, err := jpeg.DecodeConfig(bytes.NewReader(data[soi:])); err == nil && cfg.Width >= 1000 {
				end := min(soi+trail, len(data))
				return data[soi:end], filepath.Base(p)
			}
			i = soi + 2
		}
	}
	t.Skip("no embedded full-size JPEG preview found in the sample ARW files")
	return nil, ""
}

// countMarkers reports how many FFxx segments with the given marker appear in the header
// chain of a JPEG (the walk stops at SOS, so entropy-coded data is never counted).
func countMarkers(t *testing.T, data []byte, marker byte, payloadPrefix string) int {
	t.Helper()
	n, i := 0, 2
	for i+3 < len(data) && data[i] == 0xFF {
		m := data[i+1]
		if m == 0xFF {
			i++
			continue
		}
		if m == 0xDA || m == 0xD9 {
			break
		}
		if m == 0x01 || (m >= 0xD0 && m <= 0xD7) {
			i += 2
			continue
		}
		segLength := int(data[i+2])<<8 | int(data[i+3])
		if segLength < 2 || i+2+segLength > len(data) {
			t.Fatalf("countMarkers: bad segment length %d at %d", segLength, i)
		}
		if m == marker && bytes.HasPrefix(data[i+4:i+2+segLength], []byte(payloadPrefix)) {
			n++
		}
		i += 2 + segLength
	}
	return n
}
