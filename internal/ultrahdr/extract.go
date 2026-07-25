package ultrahdr

import (
	"bytes"
	"errors"
	"fmt"
)

// locateGainMap returns the byte range [start, start+size) of the appended gain-map
// JPEG inside an Ultra HDR container, read from the MPF second-image entry. The MPF
// APP2 segment is found by walking the marker chain and its MP Index IFD is parsed for
// real, so a file written by another tool — different byte order, extra index tags,
// different entry counts — is read correctly, and a malformed one is refused rather
// than guessed at. Offsets in the MPF index are relative to the start of the MP Endian
// field (see buildMPF).
func locateGainMap(data []byte) (start, size int, err error) {
	mp, mpAbs, err := findMPFSegment(data)
	if err != nil {
		return 0, 0, err
	}
	entries, err := parseMPIndex(mp)
	if err != nil {
		return 0, 0, err
	}
	if len(entries) < 2 {
		return 0, 0, fmt.Errorf("MPF index declares %d image(s), so there is no gain map", len(entries))
	}
	// Ultra HDR carries the gain map as the second individual image. The first image's
	// offset is 0 by definition (it is the file itself); every other offset is measured
	// from the MP Endian field.
	e := entries[1]
	if e.offset == 0 {
		return 0, 0, errors.New("MPF image-2 entry has no offset")
	}
	from := uint64(mpAbs) + uint64(e.offset)
	if e.size < 4 || from+uint64(e.size) > uint64(len(data)) {
		return 0, 0, fmt.Errorf("MPF image-2 (%d bytes at %d) runs past the end of the %d-byte file",
			e.size, from, len(data))
	}
	start, size = int(from), int(e.size)
	if data[start] != 0xFF || data[start+1] != 0xD8 {
		return 0, 0, errors.New("MPF image-2 does not point at a valid appended JPEG")
	}
	return start, size, nil
}

// ExtractGainMap returns a copy of the appended gain-map JPEG from an Ultra HDR file.
// The returned bytes are a standalone JPEG; its pixel values are the hdrgm-encoded
// gain (concentrated near zero, so it renders very dark without a brightening pass).
func ExtractGainMap(data []byte) ([]byte, error) {
	start, size, err := locateGainMap(data)
	if err != nil {
		return nil, fmt.Errorf("extract gain map: %w", err)
	}
	return bytes.Clone(data[start : start+size]), nil
}
