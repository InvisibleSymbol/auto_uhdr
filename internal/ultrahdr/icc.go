package ultrahdr

import (
	"fmt"
)

// ICC profiles are carried in APP2 segments introduced by this NUL-terminated identifier,
// followed by a 1-based chunk number and the total chunk count (ICC.1 Annex B.4). A profile
// larger than one segment is split across numbered chunks that a reader concatenates in
// order; a profile that fits is still written as chunk 1 of 1, never bare.
const (
	iccIdentifier = "ICC_PROFILE\x00"
	// iccChunkMax is how many profile bytes fit in one segment. The 2-byte length field
	// counts itself and caps the segment at 65535, leaving 65533 after it, minus the
	// identifier and the two chunk bytes.
	iccChunkMax = 0xFFFF - 2 - len(iccIdentifier) - 2
	// iccMaxChunks is the ceiling the 1-byte chunk counter imposes.
	iccMaxChunks = 255
)

// isICCSeg reports whether seg is an ICC profile APP2 segment.
func isICCSeg(seg []byte, marker byte) bool {
	return marker == 0xE2 && len(seg) >= 4+len(iccIdentifier)+2 &&
		string(seg[4:4+len(iccIdentifier)]) == iccIdentifier
}

// hasICCProfile reports whether the JPEG already carries an ICC profile of its own. A base
// image that does is left completely alone: its profile describes the pixels that are
// actually there, and a caller-supplied one is at best a guess about them.
func hasICCProfile(jpg []byte) bool {
	found := false
	scanSegments(jpg, func(marker byte, seg []byte) bool {
		if isICCSeg(seg, marker) {
			found = true
			return false
		}
		return true
	})
	return found
}

// iccSegments splits an ICC profile into the APP2 segments that carry it.
func iccSegments(profile []byte) ([][]byte, error) {
	if len(profile) == 0 {
		return nil, nil
	}
	n := (len(profile) + iccChunkMax - 1) / iccChunkMax
	if n > iccMaxChunks {
		return nil, fmt.Errorf("ultrahdr: %d-byte ICC profile needs %d APP2 chunks, the format allows %d",
			len(profile), n, iccMaxChunks)
	}
	segs := make([][]byte, 0, n)
	for c := range n {
		lo := c * iccChunkMax
		hi := min(lo+iccChunkMax, len(profile))
		chunk := profile[lo:hi]
		total := 2 + len(iccIdentifier) + 2 + len(chunk)
		seg := make([]byte, 0, total+2)
		seg = append(seg, 0xFF, 0xE2, byte(total>>8), byte(total))
		seg = append(seg, iccIdentifier...)
		seg = append(seg, byte(c+1), byte(n)) // chunk numbers are 1-based
		seg = append(seg, chunk...)
		segs = append(segs, seg)
	}
	return segs, nil
}

// extractICCProfile reassembles the ICC profile from a JPEG's APP2 chunks, or returns nil if
// it has none. Chunks are placed by their declared number rather than by the order they are
// met in, and a set with a missing or duplicated chunk is reported as absent rather than
// silently returning a truncated profile.
func extractICCProfile(jpg []byte) []byte {
	var chunks [][]byte
	var total int
	bad := false
	scanSegments(jpg, func(marker byte, seg []byte) bool {
		if !isICCSeg(seg, marker) {
			return true
		}
		body := seg[4+len(iccIdentifier):]
		num, count := int(body[0]), int(body[1])
		if num < 1 || count < 1 || num > count {
			bad = true
			return false
		}
		if chunks == nil {
			total = count
			chunks = make([][]byte, count)
		}
		if count != total || chunks[num-1] != nil {
			bad = true
			return false
		}
		chunks[num-1] = body[2:]
		return true
	})
	if bad || chunks == nil {
		return nil
	}
	var out []byte
	for _, c := range chunks {
		if c == nil {
			return nil // a gap: refuse rather than hand back a partial profile
		}
		out = append(out, c...)
	}
	return out
}
