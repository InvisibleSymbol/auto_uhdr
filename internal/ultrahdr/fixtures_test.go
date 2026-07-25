package ultrahdr

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/invis/arw2uhdr/internal/gainmap"
)

// sampleGainMap returns a small gain map with the given channel count and matching
// metadata (per-channel rdf:Seq metadata for the 3-channel case).
func sampleGainMap(w, h, channels int) (*gainmap.GainMap, gainmap.Metadata) {
	gm := &gainmap.GainMap{W: w, H: h, Channels: channels, Pix: make([]uint8, w*h*channels)}
	for i := range gm.Pix {
		gm.Pix[i] = uint8(i % 256)
	}
	meta := gainmap.Metadata{
		MaxLog2: [3]float64{1.5, 1.5, 1.5}, Gamma: [3]float64{1, 1, 1},
		OffsetSDR: [3]float64{0.015625, 0.015625, 0.015625},
		OffsetHDR: [3]float64{0.015625, 0.015625, 0.015625}, CapacityMax: 1.5,
	}
	if channels == 3 {
		meta.MultiChannel = true
		meta.MaxLog2 = [3]float64{1.5, 1.25, 1}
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
