package arw2uhdr_test

import (
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// fakeDecoder returns a synthetic scene-linear image, standing in for LibRaw so the
// orchestration can be tested without a real ARW / cgo.
type fakeDecoder struct{ w, h int }

func (d fakeDecoder) Decode(_ context.Context, _ string) (*arw2uhdr.Image, *arw2uhdr.RawMeta, error) {
	im := &arw2uhdr.Image{W: d.w, H: d.h, Pix: make([]float32, d.w*d.h*3)}
	for i := range im.Pix {
		im.Pix[i] = 0.6
	}
	return im, &arw2uhdr.RawMeta{Model: "FAKE", Width: d.w, Height: d.h}, nil
}

// identityCorrector passes the image through untouched (no ARW read).
type identityCorrector struct{}

func (identityCorrector) Correct(_ context.Context, img *arw2uhdr.Image, _ string) (*arw2uhdr.Image, error) {
	return img, nil
}

// failingDecoder always errors, to exercise stage-error wrapping.
type failingDecoder struct{}

func (failingDecoder) Decode(context.Context, string) (*arw2uhdr.Image, *arw2uhdr.RawMeta, error) {
	return nil, nil, errors.New("boom")
}

func writeTinyJPEG(t *testing.T, path string, w, h int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x * 8 % 256), uint8(y * 8 % 256), 200, 255})
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatal(err)
	}
}

func TestConverterWithFakeStagesProducesValidUltraHDR(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	out := filepath.Join(dir, "out.jpg")
	writeTinyJPEG(t, jpg, 64, 48)

	opts := arw2uhdr.DefaultOptions()
	opts.Register = false // skip registration on the synthetic pair
	conv := arw2uhdr.New(opts)
	conv.Decoder = fakeDecoder{w: 40, h: 30} // resized to the JPEG grid internally
	conv.Corrector = identityCorrector{}     // no ARW metadata needed

	res, err := conv.Convert(context.Background(), arw2uhdr.Input{ARW: "unused.arw", JPEG: jpg, Output: out})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if res.Width != 64 || res.Height != 48 {
		t.Errorf("result dims %dx%d, want 64x48", res.Width, res.Height)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := ultrahdr.Verify(data); err != nil {
		t.Errorf("output is not a valid Ultra HDR: %v", err)
	}
}

func TestConvertWrapsStageError(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	writeTinyJPEG(t, jpg, 16, 16)

	conv := arw2uhdr.New(arw2uhdr.DefaultOptions())
	conv.Decoder = failingDecoder{}
	_, err := conv.Convert(context.Background(), arw2uhdr.Input{ARW: "x.arw", JPEG: jpg, Output: filepath.Join(dir, "o.jpg")})

	var se *arw2uhdr.StageError
	if !errors.As(err, &se) {
		t.Fatalf("expected a StageError, got %T (%v)", err, err)
	}
	if se.Stage != arw2uhdr.StageDecode {
		t.Errorf("stage = %q, want decode", se.Stage)
	}
}

// rampDecoder stands in for LibRaw with a scene the raw-boost mode can actually act on: a luma
// ramp that matches the JPEG through the midtones (so the anchor lands at ~1) with real headroom
// in the top rows, where the JPEG is clipped. A UNIFORM image would show no boost at all — every
// pixel falls inside anchorGains' 0.12..0.90 window, so the anchor absorbs the entire ratio.
type rampDecoder struct {
	w, h    int
	poison  bool // plant one negative sample, as a hot pixel or a black-level subtraction would
	headrm  float32
	clipRow float64 // fraction of the height above which the JPEG is clipped
}

func (d rampDecoder) Decode(_ context.Context, _ string) (*arw2uhdr.Image, *arw2uhdr.RawMeta, error) {
	im := &arw2uhdr.Image{W: d.w, H: d.h, Pix: make([]float32, d.w*d.h*3)}
	for y := range d.h {
		for x := range d.w {
			i := (y*d.w + x) * 3
			v := float32(y) / float32(d.h-1)
			if float64(y)/float64(d.h-1) > d.clipRow {
				v = d.headrm
			}
			for c := range 3 {
				im.Pix[i+c] = v
			}
		}
	}
	if d.poison {
		im.Pix[(d.h/2*d.w+d.w/2)*3] = -1e-3
	}
	return im, &arw2uhdr.RawMeta{Model: "FAKE", Width: d.w, Height: d.h}, nil
}

// writeRampJPEG writes an SDR base whose luma ramps down the frame and clips white at the top,
// matching what rampDecoder produces below the clip line.
func writeRampJPEG(t *testing.T, path string, w, h int, clipRow float64) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		f := float64(y) / float64(h-1)
		v := f
		if f > clipRow {
			v = 1.0
		}
		// the decoder emits scene-linear, so encode the JPEG with the matching sRGB transfer
		s := uint8(math.Round(255 * srgbEncode(v)))
		for x := range w {
			img.Set(x, y, color.RGBA{s, s, s, 255})
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 98}); err != nil {
		t.Fatal(err)
	}
}

func srgbEncode(v float64) float64 {
	if v <= 0.0031308 {
		return 12.92 * v
	}
	return 1.055*math.Pow(v, 1/2.4) - 0.055
}

// TestDefaultOptionsConvertsWithRealBoost covers the configuration that actually ships — raw mode,
// Chroma 0.3, a 3-channel RGB gain map, full-resolution, neutralization off — end to end through
// the public API. Everything else in this file overrides some part of it, so without this the
// shipped defaults were never exercised as a set.
func TestDefaultOptionsConvertsWithRealBoost(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	out := filepath.Join(dir, "out.jpg")
	const W, H = 64, 64
	const clipRow = 0.75
	writeRampJPEG(t, jpg, W, H, clipRow)

	opts := arw2uhdr.DefaultOptions()
	opts.Register = false // the synthetic pair is already aligned
	// Assert the defaults themselves, so this test breaks if the shipped configuration moves.
	if opts.Mode != arw2uhdr.HDRRaw || opts.GainMap != arw2uhdr.GainMapRGB ||
		opts.Chroma != 0.3 || opts.GainMapScale != 1 || opts.Strength != 1.0 {
		t.Fatalf("shipped defaults moved: mode=%v gainmap=%v chroma=%v scale=%d strength=%v",
			opts.Mode, opts.GainMap, opts.Chroma, opts.GainMapScale, opts.Strength)
	}

	conv := arw2uhdr.New(opts)
	conv.Decoder = rampDecoder{w: W, h: H, headrm: 4.0, clipRow: clipRow}
	conv.Corrector = identityCorrector{}

	res, err := conv.Convert(context.Background(), arw2uhdr.Input{ARW: "unused.arw", JPEG: jpg, Output: out})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if res.GainMapChannels != 3 {
		t.Errorf("gain-map channels = %d, want 3 for the default RGB map", res.GainMapChannels)
	}
	if math.IsNaN(res.MaxBoostStops) || res.MaxBoostStops <= 0 {
		t.Errorf("MaxBoostStops = %v; the default configuration produced no boost at all", res.MaxBoostStops)
	}
	if res.MaxBoostStops > 3.0+1e-9 { // the default MaxBoost ceiling
		t.Errorf("MaxBoostStops = %v, above the 3-stop ceiling", res.MaxBoostStops)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := ultrahdr.Verify(data); err != nil {
		t.Errorf("output is not a valid Ultra HDR: %v", err)
	}
}

// TestOneNegativeRawSampleDoesNotFlattenTheGainMap is the end-to-end half of the NaN guard: a
// single sub-zero RAW sample used to make every gain-map byte uint8(NaN) = 0 and the XMP read
// hdrgm:GainMapMax="NaN", producing a structurally valid Ultra HDR file with no HDR in it. The
// conversion is otherwise identical to the one above, so MaxBoostStops must be too.
func TestOneNegativeRawSampleDoesNotFlattenTheGainMap(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	const W, H = 64, 64
	const clipRow = 0.75
	writeRampJPEG(t, jpg, W, H, clipRow)

	opts := arw2uhdr.DefaultOptions()
	opts.Register = false
	run := func(poison bool) *arw2uhdr.Result {
		conv := arw2uhdr.New(opts)
		conv.Decoder = rampDecoder{w: W, h: H, headrm: 4.0, clipRow: clipRow, poison: poison}
		conv.Corrector = identityCorrector{}
		res, err := conv.Convert(context.Background(),
			arw2uhdr.Input{ARW: "unused.arw", JPEG: jpg, Output: filepath.Join(dir, "out.jpg")})
		if err != nil {
			t.Fatalf("Convert(poison=%v): %v", poison, err)
		}
		return res
	}
	clean, poisoned := run(false), run(true)
	if math.IsNaN(poisoned.MaxBoostStops) {
		t.Fatal("one negative RAW sample drove MaxBoostStops to NaN; the gain map is all zeroes")
	}
	if poisoned.MaxBoostStops <= 0 {
		t.Fatalf("one negative RAW sample flattened the gain map: MaxBoostStops = %v", poisoned.MaxBoostStops)
	}
	// The bad sample sits in the midtones, inside anchorGains' 0.12..0.90 window, so it does shift
	// the anchor median by one sample — measured at 8.6e-6 stops. What it must not do is escape
	// that pixel's neighbourhood; anything beyond a milli-stop means the NaN is spreading again.
	if d := math.Abs(clean.MaxBoostStops - poisoned.MaxBoostStops); d > 1e-3 {
		t.Errorf("one negative RAW sample moved the whole gain map by %v stops: %v vs %v",
			d, poisoned.MaxBoostStops, clean.MaxBoostStops)
	}
}

// TestLensCorrectorReportsMissingProfileDistinctly pins a formatting bug that reached users: the
// corrector branched on `err != nil || !cp.HasDistortion` and then wrapped err with %w, so the
// second arm — an ARW that parses fine but carries no distortion data — rendered the literal
// "embedded lens params unavailable: %!w(<nil>)". Verified pre-fix.
func TestLensCorrectorReportsMissingProfileDistinctly(t *testing.T) {
	dir := t.TempDir()
	noDistortion := filepath.Join(dir, "nodist.arw")
	if err := os.WriteFile(noDistortion, minimalARW(), 0o644); err != nil {
		t.Fatal(err)
	}
	c := arw2uhdr.NewEmbeddedLensCorrector(arw2uhdr.DefaultOptions())
	img := &arw2uhdr.Image{W: 2, H: 2, Pix: make([]float32, 12)}

	_, err := c.Correct(context.Background(), img, noDistortion)
	if err == nil {
		t.Fatal("an ARW with no distortion parameters must be an error")
	}
	if !errors.Is(err, arw2uhdr.ErrNoLensProfile) {
		t.Errorf("err = %v, want ErrNoLensProfile", err)
	}
	if strings.Contains(err.Error(), "%!") {
		t.Errorf("error message contains a formatting artifact: %q", err.Error())
	}

	// The other arm — an unreadable file — must still wrap the underlying cause.
	_, err = c.Correct(context.Background(), img, filepath.Join(dir, "missing.arw"))
	if err == nil {
		t.Fatal("an unreadable ARW must be an error")
	}
	if errors.Is(err, arw2uhdr.ErrNoLensProfile) {
		t.Errorf("a read failure was reported as a missing profile: %v", err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("err = %v, want it to wrap os.ErrNotExist", err)
	}
	if strings.Contains(err.Error(), "%!") {
		t.Errorf("error message contains a formatting artifact: %q", err.Error())
	}
}

// minimalARW builds the smallest TIFF the Sony parser accepts: IFD0 with a SubIFDs pointer to an
// empty sub-IFD. It parses without error and yields no distortion parameters, which is exactly
// the branch that used to print %!w(<nil>).
func minimalARW() []byte {
	b := make([]byte, 32)
	copy(b[0:], "II")
	binary.LittleEndian.PutUint16(b[2:], 42)
	binary.LittleEndian.PutUint32(b[4:], 8)       // IFD0 offset
	binary.LittleEndian.PutUint16(b[8:], 1)       // one entry
	binary.LittleEndian.PutUint16(b[10:], 0x014a) // SubIFDs
	binary.LittleEndian.PutUint16(b[12:], 4)      // LONG
	binary.LittleEndian.PutUint32(b[14:], 1)      // count
	binary.LittleEndian.PutUint32(b[18:], 26)     // -> sub-IFD at 26
	binary.LittleEndian.PutUint32(b[22:], 0)      // no next IFD
	binary.LittleEndian.PutUint16(b[26:], 0)      // sub-IFD: no entries
	binary.LittleEndian.PutUint32(b[28:], 0)
	return b
}

// TestRendererRejectsMismatchedInputsInsteadOfCrashing covers the library seam the review flagged:
// a caller wiring its own stages can hand the renderer a RAW that does not match the SDR. That
// used to index out of range inside an imaging.ParallelBands worker, which no recover() can catch
// — the host process died. It must be an ordinary error now.
func TestRendererRejectsMismatchedInputsInsteadOfCrashing(t *testing.T) {
	r := arw2uhdr.NewRawBoostRenderer(arw2uhdr.DefaultOptions())
	white := func(w, h int) *arw2uhdr.Image {
		im := &arw2uhdr.Image{W: w, H: h, Pix: make([]float32, w*h*3)}
		for i := range im.Pix {
			im.Pix[i] = 1.0 // outside the anchor window, so the read happens in the parallel loop
		}
		return im
	}
	for _, c := range []struct{ sw, sh, rw, rh int }{{64, 64, 32, 32}, {32, 32, 64, 64}} {
		hdr, err := r.Render(context.Background(), white(c.sw, c.sh), white(c.rw, c.rh))
		if err == nil {
			t.Errorf("%dx%d sdr with %dx%d raw returned no error (hdr=%v)", c.sw, c.sh, c.rw, c.rh, hdr)
		}
		if hdr != nil {
			t.Errorf("%dx%d sdr with %dx%d raw returned an image alongside the error", c.sw, c.sh, c.rw, c.rh)
		}
	}
}

func TestConvertHonoursCancellation(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	writeTinyJPEG(t, jpg, 16, 16)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled

	conv := arw2uhdr.New(arw2uhdr.DefaultOptions())
	conv.Decoder = fakeDecoder{w: 16, h: 16}
	conv.Corrector = identityCorrector{}
	_, err := conv.Convert(ctx, arw2uhdr.Input{ARW: "x.arw", JPEG: jpg, Output: filepath.Join(dir, "o.jpg")})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}
}
