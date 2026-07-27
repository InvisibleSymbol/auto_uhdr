package icc

import (
	"encoding/binary"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/invis/arw2uhdr/internal/color"
)

// BuildOptions controls [Build]. The zero value is not usable: Space must be set.
type BuildOptions struct {
	// Space is the colour space to describe. It must be one of the RGB spaces
	// [color.Spaces] returns.
	Space color.Space

	// Description goes in the 'desc' tag, which is what image viewers and
	// exiftool display. Empty means "use the space's own label".
	Description string

	// Copyright goes in the 'cprt' tag, which ICC requires be present.
	// Empty means a permissive default.
	Copyright string

	// Created is the profile's creation timestamp. The zero value writes an
	// all-zero date field, which is legal and makes the output byte-for-byte
	// reproducible — worth having, because a profile embedded in every output
	// file otherwise makes two runs over the same input differ.
	Created time.Time

	// CurveSamples is the number of entries in each 'curv' tone curve table.
	// Zero selects 1024, which is what most shipped sRGB profiles use and is
	// fine enough that the largest reconstruction error is well under one part
	// in 16 bits. Values below 2 are rejected.
	CurveSamples int
}

// Build writes a minimal, valid ICC v2.1 matrix/TRC display profile for an RGB
// colour space.
//
// "Minimal" means exactly the nine tags a v2 matrix/TRC display profile is required
// to carry — desc, cprt, wtpt, rXYZ, gXYZ, bXYZ, rTRC, gTRC, bTRC — plus 'chad',
// which is not strictly required but without which a D65 space embedded in a
// D50-relative PCS is silently wrong on any CMM that honours it.
//
// Three details are worth stating because each is a common way to get this wrong:
//
//   - The colorants are D50-adapted. ICC's profile connection space is D50, so the
//     rXYZ/gXYZ/bXYZ tags must hold the primaries after Bradford adaptation from
//     the space's own white point, not the raw chromaticities. Writing the raw
//     values produces a profile that looks right in a hex dump and renders warm.
//   - wtpt holds D50 for the same reason, with the real white recorded in 'chad'.
//   - The three TRC tags share one byte range. That is legal, halves the size, and
//     is what littleCMS and Adobe both do.
//
// v2 is written rather than v4 deliberately: every v4 consumer reads v2, the
// reverse is not reliably true, and nothing here needs v4's parametric curves when
// a sampled table says the same thing.
func Build(opt BuildOptions) ([]byte, error) {
	s := opt.Space
	if !s.Valid() {
		return nil, fmt.Errorf("icc: cannot build a profile for %s: %w", s, color.ErrUnknownSpace)
	}
	n := opt.CurveSamples
	if n == 0 {
		n = 1024
	}
	if n < 2 {
		return nil, fmt.Errorf("icc: CurveSamples = %d, need at least 2", n)
	}
	desc := opt.Description
	if desc == "" {
		desc = s.Label()
	}
	cprt := opt.Copyright
	if cprt == "" {
		cprt = "No copyright, use freely"
	}

	prim := s.Primaries()
	// Adapt the space's own white to D50, then send the primaries through the
	// same adaptation, so the stored colorants are what the PCS expects.
	toD50 := prim.ToXYZD50()
	rc := toD50.ApplyXYZ(color.XYZ{X: 1})
	gc := toD50.ApplyXYZ(color.XYZ{Y: 1})
	bc := toD50.ApplyXYZ(color.XYZ{Z: 1})
	chad := color.Adapt(prim.WhiteXYZ(), color.D50)

	tags := []struct {
		sig  string
		data []byte
	}{
		{"desc", textDescriptionTag(desc)},
		{"cprt", textTagBytes(cprt)},
		{"wtpt", xyzTagBytes(color.D50)},
		{"chad", sf32TagBytes(chad)},
		{"rXYZ", xyzTagBytes(rc)},
		{"gXYZ", xyzTagBytes(gc)},
		{"bXYZ", xyzTagBytes(bc)},
	}
	curv := curvTagBytes(s, n)

	// Lay the file out: header, tag table, then tag data, each aligned to a
	// 4-byte boundary as ICC requires, with the three TRC tags all pointing at
	// the single shared curve.
	const trcCount = 3
	tagCount := len(tags) + trcCount
	dataStart := headerSize + 4 + tagCount*12

	type entry struct {
		sig          string
		offset, size uint32
	}
	entries := make([]entry, 0, tagCount)
	var body []byte
	pos := dataStart
	appendTag := func(sig string, data []byte) {
		entries = append(entries, entry{sig: sig, offset: uint32(pos), size: uint32(len(data))})
		body = append(body, data...)
		pos += len(data)
		for pos%4 != 0 {
			body = append(body, 0)
			pos++
		}
	}
	for _, t := range tags {
		appendTag(t.sig, t.data)
	}
	// One curve, three signatures pointing at it.
	curveOffset, curveSize := uint32(pos), uint32(len(curv))
	appendTag("rTRC", curv)
	for _, sig := range []string{"gTRC", "bTRC"} {
		entries = append(entries, entry{sig: sig, offset: curveOffset, size: curveSize})
	}

	total := dataStart + len(body)
	out := make([]byte, dataStart, total)
	writeHeader(out, opt, uint32(total))
	binary.BigEndian.PutUint32(out[headerSize:headerSize+4], uint32(tagCount))
	for i, e := range entries {
		off := headerSize + 4 + i*12
		copy(out[off:off+4], e.sig)
		binary.BigEndian.PutUint32(out[off+4:off+8], e.offset)
		binary.BigEndian.PutUint32(out[off+8:off+12], e.size)
	}
	out = append(out, body...)

	// The profile ID is an MD5 over the file with the fields an embedder may
	// rewrite zeroed. Computing it is optional in v2 but free here, and it gives
	// any consumer — and this package's own parser — a way to detect corruption.
	id, err := ComputeID(out)
	if err != nil {
		return nil, err
	}
	copy(out[84:100], id[:])
	return out, nil
}

func writeHeader(h []byte, opt BuildOptions, size uint32) {
	be := binary.BigEndian
	be.PutUint32(h[0:4], size)
	copy(h[4:8], "arw2")              // preferred CMM: none in particular, but the field wants four bytes
	be.PutUint32(h[8:12], 0x02100000) // v2.1.0
	copy(h[12:16], "mntr")            // display device class
	copy(h[16:20], "RGB ")
	copy(h[20:24], "XYZ ")
	writeDateTime(h[24:36], opt.Created)
	copy(h[36:40], "acsp")
	copy(h[40:44], "APPL") // primary platform; APPL is the conventional filler
	be.PutUint32(h[44:48], 0)
	// Device manufacturer/model left zero: this profile describes a colour
	// space, not a particular piece of hardware.
	be.PutUint64(h[56:64], 0)
	be.PutUint32(h[64:68], 0) // perceptual rendering intent
	writeXYZNumber(h[68:80], color.D50)
	copy(h[80:84], "arw2")
	// bytes 84..127 (profile ID and reserved) stay zero here; the ID is filled
	// in by Build once the whole file exists.
}

func writeDateTime(b []byte, t time.Time) {
	if t.IsZero() {
		clear(b)
		return
	}
	t = t.UTC()
	be := binary.BigEndian
	for i, v := range []int{t.Year(), int(t.Month()), t.Day(), t.Hour(), t.Minute(), t.Second()} {
		be.PutUint16(b[i*2:], uint16(v))
	}
}

func writeXYZNumber(b []byte, v color.XYZ) {
	be := binary.BigEndian
	be.PutUint32(b[0:4], toS15Fixed16(v.X))
	be.PutUint32(b[4:8], toS15Fixed16(v.Y))
	be.PutUint32(b[8:12], toS15Fixed16(v.Z))
}

func xyzTagBytes(v color.XYZ) []byte {
	b := make([]byte, 20)
	copy(b[0:4], "XYZ ")
	writeXYZNumber(b[8:20], v)
	return b
}

func sf32TagBytes(m color.Matrix3) []byte {
	b := make([]byte, 8+9*4)
	copy(b[0:4], "sf32")
	for i := range 9 {
		binary.BigEndian.PutUint32(b[8+i*4:], toS15Fixed16(m[i/3][i%3]))
	}
	return b
}

// textTagBytes writes ICC v2 textType: signature, reserved, then NUL-terminated
// 7-bit ASCII.
func textTagBytes(s string) []byte {
	a := toASCII(s)
	b := make([]byte, 8, 8+len(a)+1)
	copy(b[0:4], "text")
	b = append(b, a...)
	return append(b, 0)
}

// textDescriptionTag writes ICC v2 textDescriptionType, which is three strings in a
// trench coat: an ASCII one, a Unicode one, and a Macintosh ScriptCode one. Only
// the ASCII field carries content here; the other two are written as present but
// empty, which is what the type requires and what every reader expects.
func textDescriptionTag(s string) []byte {
	a := toASCII(s)
	n := len(a) + 1 // the count includes the terminating NUL
	b := make([]byte, 0, 12+n+8+2+67)
	b = append(b, "desc"...)
	b = append(b, 0, 0, 0, 0)
	b = binary.BigEndian.AppendUint32(b, uint32(n))
	b = append(b, a...)
	b = append(b, 0)
	b = binary.BigEndian.AppendUint32(b, 0) // Unicode language code
	b = binary.BigEndian.AppendUint32(b, 0) // Unicode count
	b = binary.BigEndian.AppendUint16(b, 0) // ScriptCode code
	b = append(b, 0)                        // ScriptCode count
	b = append(b, make([]byte, 67)...)      // ScriptCode's fixed 67-byte field
	return b
}

// toASCII replaces anything outside printable 7-bit ASCII with '?'. The v2 text
// types are defined as ASCII, and a UTF-8 profile name written into an ASCII field
// is a well-known way to produce a profile that one CMM reads and another rejects.
func toASCII(s string) []byte {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		if r >= 0x20 && r < 0x7f {
			out = append(out, byte(r))
			continue
		}
		out = append(out, '?')
	}
	return out
}

// curvTagBytes samples the space's OETF into a v2 'curv' table.
//
// The table maps device value to linear light, so it is the *decode* direction, and
// entry i is the space's EOTF at i/(n-1). Sampling the encode direction instead
// produces a profile that inverts every image's contrast, which is easy to do and
// easy to miss on a photograph of a bright scene.
func curvTagBytes(s color.Space, n int) []byte {
	b := make([]byte, 12, 12+n*2)
	copy(b[0:4], "curv")
	binary.BigEndian.PutUint32(b[8:12], uint32(n))
	for i := range n {
		x := float64(i) / float64(n-1)
		y := float64(s.Decode(float32(x)))
		v := math.Round(y * 65535)
		// The table is uint16, so out-of-range values must saturate. Nothing in
		// [0,1] can land outside, but rounding at the endpoints is worth being
		// explicit about.
		if v < 0 {
			v = 0
		}
		if v > 65535 {
			v = 65535
		}
		b = binary.BigEndian.AppendUint16(b, uint16(v))
	}
	return b
}

var (
	srgbOnce    sync.Once
	srgbProfile []byte
	srgbErr     error
)

// SRGBProfile returns a minimal, valid ICC v2 sRGB profile, suitable for embedding
// in a JPEG so the file is not ambiguous about what its pixels mean.
//
// The bytes are built once and shared, so callers must not modify the slice.
// [Build] returns a fresh slice if a mutable or customised profile is needed.
func SRGBProfile() []byte {
	srgbOnce.Do(func() {
		srgbProfile, srgbErr = Build(BuildOptions{
			Space:       color.SRGB,
			Description: "sRGB IEC61966-2.1",
		})
	})
	if srgbErr != nil {
		// Build only fails on an invalid Space, and color.SRGB is a constant, so
		// this is unreachable short of the color package's tables being broken.
		panic("icc: building the built-in sRGB profile failed: " + srgbErr.Error())
	}
	return srgbProfile
}
