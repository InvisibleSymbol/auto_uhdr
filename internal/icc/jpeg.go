package icc

import (
	"errors"
	"fmt"
	"sort"
)

// JPEG marker bytes this package cares about.
const (
	markerSOI  = 0xd8 // start of image
	markerEOI  = 0xd9 // end of image
	markerSOS  = 0xda // start of scan: entropy-coded data follows, stop parsing
	markerAPP1 = 0xe1 // EXIF lives here
	markerAPP2 = 0xe2 // ICC_PROFILE lives here
)

// iccMarker is the identifier that opens every ICC APP2 segment, NUL included.
const iccMarker = "ICC_PROFILE\x00"

// exifMarker opens an EXIF APP1 segment: "Exif" and two NUL padding bytes.
const exifMarker = "Exif\x00\x00"

// ErrBadJPEG means the byte stream is not a JPEG, or its segment structure is
// broken before the point of interest.
var ErrBadJPEG = errors.New("icc: malformed JPEG")

// segment is one marker segment: its marker byte and payload, excluding the
// two-byte length field.
type segment struct {
	marker byte
	body   []byte
}

// scanSegments walks a JPEG's marker segments up to the start of scan.
//
// It stops at SOS because everything after it is entropy-coded image data in which
// any byte pair may look like a marker. Every metadata segment a camera writes
// appears before SOS, so nothing of interest is missed, and stopping there avoids
// having to unstuff the scan.
func scanSegments(b []byte) ([]segment, error) {
	if len(b) < 2 || b[0] != 0xff || b[1] != markerSOI {
		return nil, fmt.Errorf("%w: missing SOI", ErrBadJPEG)
	}
	var segs []segment
	i := 2
	for i+1 < len(b) {
		if b[i] != 0xff {
			// Fill bytes are legal between segments; a non-0xff here means the
			// stream has desynchronised.
			return segs, fmt.Errorf("%w: expected a marker at offset %d, found 0x%02x", ErrBadJPEG, i, b[i])
		}
		// Any number of 0xff fill bytes may precede the marker code.
		j := i + 1
		for j < len(b) && b[j] == 0xff {
			j++
		}
		if j >= len(b) {
			return segs, nil
		}
		m := b[j]
		i = j + 1
		switch {
		case m == markerSOS, m == markerEOI:
			return segs, nil
		case m == 0x01, m >= 0xd0 && m <= 0xd7:
			// TEM and the restart markers are standalone: no length field.
			continue
		}
		if i+2 > len(b) {
			return segs, fmt.Errorf("%w: segment 0x%02x has no length field", ErrBadJPEG, m)
		}
		n := int(b[i])<<8 | int(b[i+1])
		if n < 2 {
			return segs, fmt.Errorf("%w: segment 0x%02x declares length %d", ErrBadJPEG, m, n)
		}
		if i+n > len(b) {
			return segs, fmt.Errorf("%w: segment 0x%02x declares %d bytes but only %d remain",
				ErrBadJPEG, m, n, len(b)-i)
		}
		segs = append(segs, segment{marker: m, body: b[i+2 : i+n]})
		i += n
	}
	return segs, nil
}

// ExtractProfile pulls an embedded ICC profile out of a JPEG and reassembles it.
//
// A profile larger than a JPEG segment can hold is split across several APP2
// segments by a convention older than the ICC specification's own text: each
// segment opens with "ICC_PROFILE\0", then a 1-based chunk number and the total
// chunk count as single bytes, then that chunk's slice of the profile. This
// function collects every such segment, checks that the declared totals agree, that
// the chunks are numbered 1..N with no gaps or repeats, and concatenates them in
// chunk-number order rather than in file order — writers are supposed to emit them
// in order, but the numbering is what the convention says is authoritative.
//
// It returns [ErrNoProfile] when there is no APP2 ICC segment at all, which is the
// common case for camera JPEGs and is not an error condition for the caller.
func ExtractProfile(jpg []byte) ([]byte, error) {
	segs, err := scanSegments(jpg)
	// A truncated JPEG may still have yielded the segments we want, so the scan
	// error is only fatal if nothing was found.
	type chunk struct {
		n, total int
		data     []byte
	}
	chunks := make([]chunk, 0, len(segs))
	for _, s := range segs {
		if s.marker != markerAPP2 || len(s.body) < len(iccMarker)+2 {
			continue
		}
		if string(s.body[:len(iccMarker)]) != iccMarker {
			continue
		}
		hdr := s.body[len(iccMarker):]
		chunks = append(chunks, chunk{n: int(hdr[0]), total: int(hdr[1]), data: hdr[2:]})
	}
	if len(chunks) == 0 {
		if err != nil {
			return nil, fmt.Errorf("%w (and the segment scan stopped early: %v)", ErrNoProfile, err)
		}
		return nil, ErrNoProfile
	}

	total := chunks[0].total
	// Some writers emit a single unnumbered-looking chunk with total 0 or 1.
	// Treat 0 as 1 rather than rejecting a profile that is otherwise fine.
	if total == 0 {
		total = 1
	}
	seen := make(map[int]bool, len(chunks))
	for _, c := range chunks {
		ct := c.total
		if ct == 0 {
			ct = 1
		}
		if ct != total {
			return nil, fmt.Errorf("%w: APP2 chunks disagree on the total count (%d vs %d)", ErrMalformed, total, ct)
		}
		if c.n < 1 || c.n > total {
			return nil, fmt.Errorf("%w: APP2 chunk number %d is outside 1..%d", ErrMalformed, c.n, total)
		}
		if seen[c.n] {
			return nil, fmt.Errorf("%w: APP2 chunk %d appears twice", ErrMalformed, c.n)
		}
		seen[c.n] = true
	}
	if len(seen) != total {
		missing := make([]int, 0, total-len(seen))
		for i := 1; i <= total; i++ {
			if !seen[i] {
				missing = append(missing, i)
			}
		}
		return nil, fmt.Errorf("%w: profile is split into %d APP2 chunks but %v are missing", ErrMalformed, total, missing)
	}
	sort.Slice(chunks, func(i, j int) bool { return chunks[i].n < chunks[j].n })

	size := 0
	for _, c := range chunks {
		size += len(c.data)
	}
	out := make([]byte, 0, size)
	for _, c := range chunks {
		out = append(out, c.data...)
	}
	return out, nil
}

// ExtractEXIF returns the TIFF byte stream from a JPEG's APP1 "Exif\0\0" segment,
// starting at the TIFF header (the "II"/"MM" byte-order mark), or nil if there is
// none. The returned slice aliases jpg.
func ExtractEXIF(jpg []byte) []byte {
	segs, _ := scanSegments(jpg)
	for _, s := range segs {
		if s.marker == markerAPP1 && len(s.body) > len(exifMarker) && string(s.body[:len(exifMarker)]) == exifMarker {
			return s.body[len(exifMarker):]
		}
	}
	return nil
}

// IdentifyJPEG works out what colour space a JPEG's pixels are in, using every
// source of evidence the file offers, best first.
//
//  1. An embedded ICC profile, measured. This is authoritative when present.
//  2. EXIF ColorSpace and the interoperability index, which is all a camera JPEG
//     normally carries and which distinguishes sRGB from Adobe RGB — the only two
//     choices the EXIF tag can express.
//  3. Nothing: [color.Unknown], with evidence saying so.
//
// Step 3 is the important one. Silently assuming sRGB is what this package exists
// to stop; a caller that wants that assumption should make it explicitly, where a
// reader can see it.
func IdentifyJPEG(jpg []byte) Identification {
	var ev []string
	raw, err := ExtractProfile(jpg)
	switch {
	case err == nil:
		id, _, perr := IdentifyBytes(raw)
		if perr == nil && id.OK() {
			id.Evidence = append([]string{fmt.Sprintf("embedded ICC profile, %d bytes", len(raw))}, id.Evidence...)
			return id
		}
		ev = append(ev, fmt.Sprintf("embedded ICC profile of %d bytes did not identify a space", len(raw)))
		ev = append(ev, id.Evidence...)
	case errors.Is(err, ErrNoProfile):
		ev = append(ev, "no embedded ICC profile")
	default:
		ev = append(ev, "embedded ICC profile unusable: "+err.Error())
	}

	tiff := ExtractEXIF(jpg)
	if tiff == nil {
		ev = append(ev, "no EXIF block")
		return unknownID(ev...)
	}
	ec, err := ParseEXIFColor(tiff)
	if err != nil {
		ev = append(ev, "EXIF unreadable: "+err.Error())
		return unknownID(ev...)
	}
	id := ec.Identify()
	id.Evidence = append(ev, id.Evidence...)
	return id
}
