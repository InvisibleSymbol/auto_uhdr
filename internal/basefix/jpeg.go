package basefix

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"

	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/xmath"
)

var (
	// ErrNotJPEG is returned when the base handed to [Apply] is not a JPEG. The check is
	// deliberate: without it the metadata scan below would read whatever the bytes
	// happened to be and the encoder would quietly produce a file with no EXIF.
	ErrNotJPEG = errors.New("basefix: base is not a JPEG")

	// ErrBadInput reports an input this package cannot work from: a nil or malformed
	// image, mismatched dimensions, or a colour space of [color.Unknown]. Unknown is
	// rejected rather than assumed to be sRGB, because assuming it silently applies the
	// wrong transfer function to every recovered highlight.
	ErrBadInput = errors.New("basefix: unusable input")
)

// JPEG marker bytes used by the segment walk. APP0..APP15 are 0xE0..0xEF.
const (
	jpegMarkerCOM = 0xFE
	jpegMarkerSOI = 0xD8
	jpegMarkerEOI = 0xD9
	jpegMarkerSOS = 0xDA
	jpegMarkerTEM = 0x01
)

// carrySegments returns the source's leading metadata segments — every APPn and COM ahead
// of the first coding marker — verbatim, ready to be spliced into a freshly encoded file.
//
// Go's image/jpeg writes only SOI, DQT, SOF0, DHT, SOS and EOI. Everything the camera
// recorded about the picture (EXIF, and on these files that is 45 KB of it: exposure,
// lens, orientation, timestamps, the colour-space tag this pipeline reads back) lives in
// segments the encoder does not know about, so a plain re-encode silently strips them.
// Copying them across is not an optimisation; it is the difference between a photograph
// and a bitmap.
//
// dropped names what was deliberately not carried, so a caller can report it rather than
// discover it. The only such segment is MPF (APP2, "MPF\0"): it is an index of absolute
// byte offsets into the *old* file, pointing at a preview image that is not at those
// offsets after re-encoding. Copying it would produce a file whose own index is a lie,
// which is worse than not having one.
func carrySegments(src []byte) (segs [][]byte, dropped []string, err error) {
	if len(src) < 2 || src[0] != 0xFF || src[1] != jpegMarkerSOI {
		return nil, nil, ErrNotJPEG
	}
	for i := 2; i+1 < len(src); {
		if src[i] != 0xFF {
			return nil, nil, fmt.Errorf("basefix: expected a marker at offset %d, got 0x%02X", i, src[i])
		}
		marker := src[i+1]
		if marker == 0xFF { // fill byte between markers
			i++
			continue
		}
		// A coding marker ends the metadata block: everything of interest precedes the
		// first DQT/DHT/SOF/SOS. Stopping here rather than walking the whole file also
		// keeps entropy-coded data from ever being mistaken for a segment.
		isAPPn := marker >= 0xE0 && marker <= 0xEF
		if !isAPPn && marker != jpegMarkerCOM {
			return segs, dropped, nil
		}
		if marker == jpegMarkerEOI || marker == jpegMarkerSOS || marker == jpegMarkerTEM {
			return segs, dropped, nil
		}
		if i+4 > len(src) {
			return nil, nil, fmt.Errorf("basefix: truncated segment header at offset %d", i)
		}
		n := int(src[i+2])<<8 | int(src[i+3])
		if n < 2 || i+2+n > len(src) {
			return nil, nil, fmt.Errorf("basefix: invalid segment length %d at offset %d", n, i)
		}
		seg := src[i : i+2+n]
		if isMPF(seg, marker) {
			dropped = append(dropped, "APP2/MPF")
		} else {
			segs = append(segs, seg)
		}
		i += 2 + n
	}
	return segs, dropped, nil
}

// isMPF reports whether seg is the Multi-Picture Format APP2 segment.
func isMPF(seg []byte, marker byte) bool {
	return marker == 0xE2 && len(seg) >= 8 && bytes.Equal(seg[4:8], []byte("MPF\x00"))
}

// spliceSegments inserts segs immediately after the SOI of a freshly encoded JPEG. That
// position is correct because image/jpeg emits no APPn of its own, so there is nothing to
// order against, and the source's own relative order — JFIF APP0 first where present, then
// EXIF APP1 — is preserved exactly as the camera wrote it.
func spliceSegments(encoded []byte, segs [][]byte) ([]byte, error) {
	if len(encoded) < 2 || encoded[0] != 0xFF || encoded[1] != jpegMarkerSOI {
		return nil, ErrNotJPEG
	}
	out := make([]byte, 0, len(encoded)+segBytes(segs))
	out = append(out, encoded[:2]...)
	for _, s := range segs {
		out = append(out, s...)
	}
	return append(out, encoded[2:]...), nil
}

// segBytes totals the carried metadata, for reporting.
func segBytes(segs [][]byte) (n int) {
	for _, s := range segs {
		n += len(s)
	}
	return n
}

// encodeRGBA runs the codec and re-attaches the carried metadata.
func encodeRGBA(img *image.RGBA, quality int, segs [][]byte) ([]byte, error) {
	var buf bytes.Buffer
	// The encoded size is dominated by the scan; pre-sizing at ~1 byte per pixel keeps
	// bytes.Buffer from repeatedly re-allocating a 20-megapixel scan.
	buf.Grow(img.Rect.Dx()*img.Rect.Dy() + 1<<16)
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, fmt.Errorf("basefix: encode base: %w", err)
	}
	return spliceSegments(buf.Bytes(), segs)
}

// code8 quantises an encoded level to an 8-bit code with round-half-up, matching the
// rounding the rest of the pipeline's 8-bit conversions use.
func code8(e float64) uint8 { return uint8(xmath.Clamp(e*255+0.5, 0, 255)) }

// quantise fills an 8-bit RGBA buffer from a linear working-space image, going through the
// options' colour space, and returns it. This is the exact quantisation [Apply] applies to
// its own output, so running it over untouched pixels reproduces the codec's input without
// any reconstruction in the way.
func quantise(im *imaging.Image, o Options) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, im.W, im.H))
	w := im.W
	imaging.ParallelRows(im.H, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			for x := range w {
				i := (y*w + x) * 3
				er, eg, eb := o.Space.EncodeFromWorking(im.Pix[i], im.Pix[i+1], im.Pix[i+2])
				d := dst.PixOffset(x, y)
				dst.Pix[d+0] = code8(float64(er))
				dst.Pix[d+1] = code8(float64(eg))
				dst.Pix[d+2] = code8(float64(eb))
				dst.Pix[d+3] = 0xFF
			}
		}
	})
	return dst
}

// ReencodeOnly runs the JPEG codec over pixels this package has not touched, and returns
// the resulting file.
//
// It exists to separate two costs that are otherwise reported as one. Go's image/jpeg is
// 4:2:0 with its own quantisation tables and no way to match the camera's, so a round trip
// moves pixels — including in regions the reconstruction never reaches. Comparing [Apply]'s
// output against the original base therefore measures codec and reconstruction together.
// Comparing it against ReencodeOnly's output isolates the reconstruction; comparing
// ReencodeOnly against the original isolates the codec. Any claim about what
// reconstruction costs that has not been through that subtraction is measuring the wrong
// thing.
//
// [Options.Enabled] is ignored here — asking for a re-encode is already the request.
func ReencodeOnly(baseJPEG []byte, sdrLinear *imaging.Image, o Options) (Result, error) {
	o.normalize()
	if err := checkInputs(baseJPEG, sdrLinear, o); err != nil {
		return Result{}, err
	}
	segs, dropped, err := carrySegments(baseJPEG)
	if err != nil {
		return Result{}, err
	}
	out, err := encodeRGBA(quantise(sdrLinear, o), o.Quality, segs)
	if err != nil {
		return Result{}, err
	}
	return Result{
		JPEG:            out,
		SDRLinear:       sdrLinear,
		Changed:         false,
		DroppedSegments: dropped,
		Stats: Stats{
			Space:           o.Space,
			Quality:         o.Quality,
			BytesBefore:     len(baseJPEG),
			BytesAfter:      len(out),
			MetadataBytes:   segBytes(segs),
			DroppedSegments: dropped,
		},
	}, nil
}

// checkInputs validates what every entry point needs.
func checkInputs(baseJPEG []byte, sdrLinear *imaging.Image, o Options) error {
	if len(baseJPEG) < 2 || baseJPEG[0] != 0xFF || baseJPEG[1] != jpegMarkerSOI {
		return ErrNotJPEG
	}
	if sdrLinear == nil {
		return fmt.Errorf("%w: sdrLinear is nil", ErrBadInput)
	}
	if err := sdrLinear.Validate(); err != nil {
		return fmt.Errorf("%w: sdrLinear: %w", ErrBadInput, err)
	}
	if !o.Space.Valid() {
		return fmt.Errorf("%w: colour space is %v; pass what icc.IdentifyJPEG measured on the same bytes",
			ErrBadInput, o.Space)
	}
	return nil
}
