package arw2uhdr_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	stdcolor "image/color"
	"image/jpeg"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/icc"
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
			img.Set(x, y, stdcolor.RGBA{uint8(x * 8 % 256), uint8(y * 8 % 256), 200, 255})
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
			img.Set(x, y, stdcolor.RGBA{s, s, s, 255})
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

// limitDecoder reports a per-frame LinearLimit alongside a raw whose relationship to the base
// changes character across it. Below limitPoisonFrom the SDR/RAW ratio is the tone-dependent
// 0.8+3.2t a genuine exposure difference produces; above it every sample sits at a flat 0.9,
// implying a ratio near 1 — which is what LibRaw's blend_highlights leaves behind when it
// rebuilds a clipped channel out of its unclipped neighbours. So a limit of 0.45 must exclude
// that block from the anchor fit and a limit of 1.0 ("linear all the way up") must let it in.
//
// rampDecoder cannot stand in for this. Below its clip line its raw equals the base's linear
// value exactly, so the ratio is 1 everywhere and dropping the high-RAW samples changes
// nothing; above it the base sits at linear 1.0, which fitAnchor's anchorClipLin threshold
// already drops whatever the limit says. Neither half can register a limit at all.
type limitDecoder struct {
	w, h  int
	limit float64
}

// limitPoisonFrom is a tone, not a RAW level: the base ramps linearly with the row, so the
// block starts at 60% height and ends where anchorClipLin drops the base at 0.95. That leaves
// roughly a third of the frame both above the 0.45 limit and below the clip threshold, which
// is the only region where the limit can decide anything.
const limitPoisonFrom = 0.60

func (d limitDecoder) Decode(_ context.Context, _ string) (*arw2uhdr.Image, *arw2uhdr.RawMeta, error) {
	im := &arw2uhdr.Image{W: d.w, H: d.h, Pix: make([]float32, d.w*d.h*3)}
	for y := range d.h {
		t := float64(y) / float64(d.h-1)
		v := float32(t / (0.8 + 3.2*t))
		if t >= limitPoisonFrom {
			v = 0.9
		}
		for x := range d.w {
			i := (y*d.w + x) * 3
			im.Pix[i], im.Pix[i+1], im.Pix[i+2] = v, v, v
		}
	}
	return im, &arw2uhdr.RawMeta{Model: "FAKE", Width: d.w, Height: d.h, LinearLimit: d.limit}, nil
}

// TestRawLinearLimitReachesTheRendition pins the one link in the chain that has no other
// witness: RawMeta.LinearLimit -> Scene.Raw -> hdrRenderer.ForScene -> hdrbuild's anchor
// filter. hdrbuild's own tests set Options.RawLinearLimit directly and the library's tests
// use decoders that never report one, so deleting the assignment in ForScene left the whole
// suite green except for the sample-gated measurements, which do not run without an ARW.
//
// A dropped limit does not fail: it renders every frame as if LibRaw's reconstructed
// highlights were real measurements, which is the finding that put the field there.
func TestRawLinearLimitReachesTheRendition(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	const W, H = 64, 64
	// clipRow 1.0 leaves the base a clean linear ramp: the tone at which the anchor is
	// evaluated has to come from the RAW's limit, not from where the base happens to clip.
	writeRampJPEG(t, jpg, W, H, 1.0)

	opts := arw2uhdr.DefaultOptions()
	opts.Register = false
	run := func(limit float64) (*arw2uhdr.Result, []byte) {
		out := filepath.Join(dir, fmt.Sprintf("out-%.2f.jpg", limit))
		conv := arw2uhdr.New(opts)
		conv.Decoder = limitDecoder{w: W, h: H, limit: limit}
		conv.Corrector = identityCorrector{}
		res, err := conv.Convert(context.Background(),
			arw2uhdr.Input{ARW: "unused.arw", JPEG: jpg, Output: out})
		if err != nil {
			t.Fatalf("Convert(limit=%v): %v", limit, err)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return res, data
	}

	limited, limitedData := run(0.45)
	unlimited, unlimitedData := run(1.0)
	if limited.Render == nil || unlimited.Render == nil {
		t.Fatal("the default renderer reported no RenderStats, so the anchor cannot be compared")
	}
	t.Logf("anchor at white: limit 0.45 -> %.4f, limit 1.00 -> %.4f; max boost %.4f vs %.4f stops; "+
		"%d vs %d bytes", limited.Render.AnchorAtWhite[0], unlimited.Render.AnchorAtWhite[0],
		limited.MaxBoostStops, unlimited.MaxBoostStops, len(limitedData), len(unlimitedData))

	// The anchor is the number the limit exists to protect, so assert on it rather than only
	// on the bytes: the reconstructed block claims a ratio near 1 where the clean tones below
	// it imply ~0.8+3.2*0.60, and letting it into the fit drags the anchor down by more than
	// the whole spread of measured limits could account for.
	if got, floor := limited.Render.AnchorAtWhite[0], 0.8*(0.8+3.2*limitPoisonFrom); got < floor {
		t.Errorf("with LinearLimit 0.45 the anchor at white is %.4f, want >= %.4f: the "+
			"reconstructed highlights got into the fit, so the limit never reached hdrbuild",
			got, floor)
	}
	if got := unlimited.Render.AnchorAtWhite[0]; got > 1.5 {
		t.Fatalf("even at LinearLimit 1.0 the anchor at white is %.4f, so the reconstructed "+
			"block never poisoned anything and this test measured nothing", got)
	}
	if bytes.Equal(limitedData, unlimitedData) {
		t.Error("the same scene decoded at LinearLimit 0.45 and 1.0 produces byte-identical " +
			"output: the per-frame limit is reported but not acted on")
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

// capturingHandler records the attributes of every Debug record, so a test can assert that a
// diagnostic actually reached the caller's logger rather than merely being computed.
type capturingHandler struct {
	mu   *sync.Mutex
	recs *[]map[string]any
}

func (h capturingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h capturingHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h capturingHandler) WithGroup(string) slog.Handler            { return h }
func (h capturingHandler) Handle(_ context.Context, r slog.Record) error {
	m := map[string]any{"msg": r.Message}
	r.Attrs(func(a slog.Attr) bool { m[a.Key] = a.Value.Any(); return true })
	h.mu.Lock()
	defer h.mu.Unlock()
	*h.recs = append(*h.recs, m)
	return nil
}

// TestBoostCeilingTruncationIsReported pins the one user-visible consequence of MaxBoost meaning
// two different things: hdrbuild's softShoulder caps an absolute value (2^stops) while
// gainmap.Compute caps the SDR->HDR ratio, so wherever SDR < 1 the encoder clamps samples the
// renderer was happy to produce and the highlight reconstructs dimmer than asked. The encoder
// computes that loss; this asserts it reaches the caller's logger, because a statistic nothing
// consumes is the same as no statistic. It drives the encoder stage directly, with hand-built
// SDR/HDR pairs, rather than through hdrbuild: anchorGains normalises a synthetic scene so
// thoroughly that the ratio stays under the cap, which is exactly why the divergence is only
// visible on real data under a hard push.
func TestBoostCeilingTruncationIsReported(t *testing.T) {
	const W, H = 32, 32
	jpgPath := filepath.Join(t.TempDir(), "base.jpg")
	writeRampJPEG(t, jpgPath, W, H, 1.0)
	base, err := os.ReadFile(jpgPath)
	if err != nil {
		t.Fatal(err)
	}

	// A dim SDR ramp under an HDR image pinned at the absolute ceiling: for an SDR sample s the
	// required ratio is ceiling/s, which grows without bound as s falls. This is precisely the
	// geometry softShoulder produces and gainmap's ratio cap then clamps.
	const ceilStops = 2.0
	newPair := func() (*arw2uhdr.Image, *arw2uhdr.Image) {
		sdr := &arw2uhdr.Image{W: W, H: H, Pix: make([]float32, W*H*3)}
		hdr := &arw2uhdr.Image{W: W, H: H, Pix: make([]float32, W*H*3)}
		for y := range H {
			for x := range W {
				s := float32(0.05 + 0.95*float64(x)/float64(W-1))
				for c := range 3 {
					i := (y*W+x)*3 + c
					sdr.Pix[i] = s
					hdr.Pix[i] = float32(math.Exp2(ceilStops))
				}
			}
		}
		return sdr, hdr
	}

	run := func(maxBoost float64) map[string]any {
		t.Helper()
		var mu sync.Mutex
		var recs []map[string]any
		opts := arw2uhdr.DefaultOptions()
		opts.MaxBoost = maxBoost
		opts.Logger = slog.New(capturingHandler{mu: &mu, recs: &recs})
		sdr, hdr := newPair()
		if _, err := arw2uhdr.NewGoEncoder(opts).Encode(context.Background(), base, sdr, hdr); err != nil {
			t.Fatalf("Encode(maxBoost=%v): %v", maxBoost, err)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, r := range recs {
			if strings.Contains(r["msg"].(string), "truncated") {
				return r
			}
		}
		return nil
	}

	// The dimmest sample asks for ceilStops - log2(0.05) = 6.32 stops, far over a 3-stop cap.
	got := run(3.0)
	if got == nil {
		t.Fatalf("no truncation reported though the dimmest sample needs %.2f stops against a 3-stop cap",
			ceilStops-math.Log2(0.05))
	}
	if frac, _ := got["truncated_frac"].(float64); frac <= 0 {
		t.Errorf("truncated_frac = %v, want > 0", frac)
	}
	if req, _ := got["max_required_stops"].(float64); req <= 3.0 {
		t.Errorf("max_required_stops = %v, want above the 3.0-stop ceiling that caused the clamp", req)
	}

	// A ceiling above what any sample asks for must stay quiet, so the diagnostic means
	// something when it does fire.
	if r := run(8.0); r != nil {
		t.Errorf("reported truncation under a ceiling no sample reaches: %v", r)
	}
}

// TestOutputCarriesAnICCProfile covers S3: the Ultra HDR spec requires the primary image to
// carry an ICC profile and a Sony camera JPEG has none to inherit — it signals sRGB through
// EXIF ColorSpace=1 / InteropIndex "R98", which is not a profile. The encoder therefore
// synthesises one. Measured on the real samples the segment costs 2598 bytes (a 2580-byte
// v2 profile plus the APP2 wrapper), 0.02% of a 12 MB output.
func TestOutputCarriesAnICCProfile(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	out := filepath.Join(dir, "out.jpg")
	writeTinyJPEG(t, jpg, 64, 48)

	opts := arw2uhdr.DefaultOptions()
	opts.Register = false
	conv := arw2uhdr.New(opts)
	conv.Decoder = fakeDecoder{w: 64, h: 48}
	conv.Corrector = identityCorrector{}
	if _, err := conv.Convert(context.Background(),
		arw2uhdr.Input{ARW: "unused.arw", JPEG: jpg, Output: out}); err != nil {
		t.Fatalf("Convert: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	prof, err := icc.ExtractProfile(data)
	if err != nil {
		t.Fatalf("no ICC profile on the primary image: %v", err)
	}
	if id := icc.IdentifyJPEG(data); id.Space != color.SRGB {
		t.Errorf("the attached profile identifies as %v, want sRGB (%s)", id.Space, id)
	}
	if !bytes.Equal(prof, icc.SRGBProfile()) {
		t.Errorf("attached %d profile bytes, want icc.SRGBProfile()'s %d", len(prof), len(icc.SRGBProfile()))
	}
	// Adding an APP2 segment shifts every MPF offset in the container; the file has to
	// still parse as Ultra HDR and still decode as a JPEG.
	if err := ultrahdr.Verify(data); err != nil {
		t.Errorf("the ICC segment broke the container: %v", err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
		t.Errorf("the ICC segment broke the primary image: %v", err)
	}
}

// TestBaseWithItsOwnProfileKeepsIt is the other half: a base that arrives tagged describes
// the pixels that are actually there, so a synthesised profile must not overwrite it.
func TestBaseWithItsOwnProfileKeepsIt(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	out := filepath.Join(dir, "out.jpg")
	writeTinyJPEG(t, jpg, 64, 48)

	p3, err := icc.Build(icc.BuildOptions{Space: color.DisplayP3})
	if err != nil {
		t.Fatal(err)
	}
	tagged, err := os.ReadFile(jpg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jpg, withICC(t, tagged, p3), 0o644); err != nil {
		t.Fatal(err)
	}

	opts := arw2uhdr.DefaultOptions()
	opts.Register = false
	conv := arw2uhdr.New(opts)
	conv.Decoder = fakeDecoder{w: 64, h: 48}
	conv.Corrector = identityCorrector{}
	if _, err := conv.Convert(context.Background(),
		arw2uhdr.Input{ARW: "unused.arw", JPEG: jpg, Output: out}); err != nil {
		t.Fatalf("Convert: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	got, err := icc.ExtractProfile(data)
	if err != nil {
		t.Fatalf("the base's own profile did not survive: %v", err)
	}
	if !bytes.Equal(got, p3) {
		t.Errorf("output carries %d profile bytes, want the base's own %d", len(got), len(p3))
	}
	if bytes.Equal(got, icc.SRGBProfile()) {
		t.Error("the base's Display P3 profile was replaced with the synthesised sRGB one")
	}
}

// withICC splices an ICC_PROFILE APP2 segment in immediately after SOI. One segment is
// enough for the sizes used here; the 65533-byte multi-chunk form is internal/icc's problem,
// not this test's.
func withICC(t *testing.T, jpg, profile []byte) []byte {
	t.Helper()
	const sig = "ICC_PROFILE\x00"
	payload := make([]byte, 0, len(sig)+2+len(profile))
	payload = append(payload, sig...)
	payload = append(payload, 1, 1) // chunk 1 of 1
	payload = append(payload, profile...)
	if len(payload)+2 > 0xFFFF {
		t.Fatalf("profile too large for a single APP2 segment (%d bytes)", len(payload))
	}
	var out []byte
	out = append(out, jpg[:2]...) // SOI
	out = append(out, 0xFF, 0xE2)
	out = binary.BigEndian.AppendUint16(out, uint16(len(payload)+2))
	out = append(out, payload...)
	return append(out, jpg[2:]...)
}

// convertRamp runs the shipped pipeline over a synthetic ramp pair and returns the Result.
// clipRow < 1 clips the JPEG above that fraction of the height and gives the RAW real
// headroom there; clipRow >= 1 leaves the pair unclipped and identical, which isolates the
// display boost from highlight recovery.
func convertRamp(t *testing.T, o arw2uhdr.Options, clipRow float64, headroom float32) *arw2uhdr.Result {
	t.Helper()
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	out := filepath.Join(dir, "out.jpg")
	const W, H = 64, 64
	writeRampJPEG(t, jpg, W, H, clipRow)

	o.Register = false // the synthetic pair is already aligned
	conv := arw2uhdr.New(o)
	conv.Decoder = rampDecoder{w: W, h: H, headrm: headroom, clipRow: clipRow}
	conv.Corrector = identityCorrector{}

	res, err := conv.Convert(context.Background(), arw2uhdr.Input{ARW: "unused.arw", JPEG: jpg, Output: out})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	return res
}

// rampImages builds the scene-linear pair convertRamp feeds through the pipeline, as public
// [arw2uhdr.Image] values, so a stage can be exercised on its own without the container in
// the way. clip >= 1 leaves the two identical.
func rampImages(w, h int, clip float64, headroom float32) (sdr, rawLin *arw2uhdr.Image) {
	sdr = &arw2uhdr.Image{W: w, H: h, Pix: make([]float32, w*h*3)}
	rawLin = &arw2uhdr.Image{W: w, H: h, Pix: make([]float32, w*h*3)}
	for y := range h {
		f := float64(y) / float64(h-1)
		s, r := float32(f), float32(f)
		if f > clip {
			s, r = 1.0, headroom
		}
		for x := range w {
			i := (y*w + x) * 3
			for c := range 3 {
				sdr.Pix[i+c], rawLin.Pix[i+c] = s, r
			}
		}
	}
	return sdr, rawLin
}

// TestStrengthZeroLeavesTheSDRUntouchedInEveryMode is review finding A9's regression, stated
// at the renderer so it can be exact. Strength used to be stops in HDRHighlight and a
// multiplier in HDRRaw, so Strength 0 meant "the SDR untouched" in one mode and "highlight
// recovery anyway" in the other — 0.571 stops, measured on the sample set. Strength is one
// multiplier now, and 0 has to leave every sample bit-for-bit where it was, in all three
// modes, on a pair whose top quarter is clipped in the SDR and has 4x headroom in the RAW.
func TestStrengthZeroLeavesTheSDRUntouchedInEveryMode(t *testing.T) {
	for _, m := range []struct {
		name string
		mode arw2uhdr.HDRMode
	}{
		{"raw", arw2uhdr.HDRRaw},
		{"highlight", arw2uhdr.HDRHighlight},
		{"develop", arw2uhdr.HDRDevelop},
	} {
		t.Run(m.name, func(t *testing.T) {
			o := arw2uhdr.DefaultOptions()
			o.Mode, o.Strength = m.mode, 0
			sdr, rawLin := rampImages(64, 64, 0.75, 4.0)
			hdr, err := arw2uhdr.NewRawBoostRenderer(o).Render(context.Background(), sdr, rawLin)
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			diff, worst := 0, 0.0
			for i := range sdr.Pix {
				if hdr.Pix[i] != sdr.Pix[i] {
					diff++
					if s := float64(sdr.Pix[i]); s > 1e-6 {
						worst = math.Max(worst, math.Abs(math.Log2(float64(hdr.Pix[i])/s)))
					}
				}
			}
			if diff != 0 {
				t.Errorf("%d of %d samples moved at Strength 0, by up to %.4f stops", diff, len(sdr.Pix), worst)
			}
		})
	}
}

// TestStrengthZeroDeclaresNoBoostEndToEnd is the container half of the same finding: a file
// whose gain map still advertised headroom would push highlights on an HDR display however
// flat the rendition was. 1e-6 rather than 0 because internal/gainmap floors the encoded
// range there to avoid a degenerate min==max map; that is 2^1e-6 = 1.0000007x, and the
// renderer's own output is exactly untouched (the test above).
func TestStrengthZeroDeclaresNoBoostEndToEnd(t *testing.T) {
	for _, m := range []struct {
		name string
		mode arw2uhdr.HDRMode
	}{
		{"raw", arw2uhdr.HDRRaw},
		{"highlight", arw2uhdr.HDRHighlight},
		{"develop", arw2uhdr.HDRDevelop},
	} {
		t.Run(m.name, func(t *testing.T) {
			o := arw2uhdr.DefaultOptions()
			o.Mode, o.Strength = m.mode, 0
			if got := convertRamp(t, o, 0.75, 4.0).MaxBoostStops; got > 1e-6 {
				t.Errorf("MaxBoostStops = %v at Strength 0, want no more than the 1e-6 encoding floor", got)
			}
		})
	}
}

// TestHighlightStrengthCountsStopsAtThePlateau pins what --strength means in HDRHighlight.
//
// hdrbuild moved that mode's magnitude into Options.HighlightStops and defaults the field to
// 1.5; [arw2uhdr.Options] pins it to 1.0 instead, because the rendition this package shipped
// was one stop of display lift at Strength 1. The pair here is unclipped and identical, so the
// recovery splice contributes exactly nothing (recovered == sdr) and the whole boost is the
// display lift: Strength is then readable directly off MaxBoostStops. Measured over a clipped
// ramp with nothing saturating, the pinned 1.0 matches the pre-A9 stops-valued Strength 1 in
// 27360 of 27360 samples while hdrbuild's 1.5 differs in 13824 of them by up to 0.500 stops.
func TestHighlightStrengthCountsStopsAtThePlateau(t *testing.T) {
	for _, s := range []float64{0.5, 1.0, 2.0} {
		o := arw2uhdr.DefaultOptions()
		o.Mode, o.Strength = arw2uhdr.HDRHighlight, s
		o.MaxBoost = 8 // above anything these settings reach, so nothing is clamped
		res := convertRamp(t, o, 1.0, 0)
		if math.Abs(res.MaxBoostStops-s) > 0.02 {
			t.Errorf("Strength %v gave %.4f stops at the plateau, want %v (HighlightStops must stay pinned at 1.0)",
				s, res.MaxBoostStops, s)
		}
	}
}

// TestOptionsValidateRejectsWhatThePipelineWouldHaveAbsorbed is review finding A4. Every case
// below used to convert successfully and report success: hdrbuild floors a negative Strength
// at 0, Clamp01 pulls Chroma back into range, gainmap raises a sub-1 ScaleFactor to 1, and
// each resolver's default: branch turned an out-of-range enum into some arbitrary valid mode.
// A NaN is worse than clamped — it compares false against every bound and propagates to
// hdrgm:GainMapMax.
func TestOptionsValidateRejectsWhatThePipelineWouldHaveAbsorbed(t *testing.T) {
	valid := arw2uhdr.DefaultOptions()
	with := func(f func(*arw2uhdr.Options)) arw2uhdr.Options {
		o := arw2uhdr.DefaultOptions()
		f(&o)
		return o
	}
	inf := math.Inf(1)

	for _, tc := range []struct {
		name string
		o    arw2uhdr.Options
		want string // a substring the joined message must name; "" means the Options is valid
	}{
		{"defaults", valid, ""},
		{"zero value", arw2uhdr.Options{}, "MaxBoost"},
		{"strength negative", with(func(o *arw2uhdr.Options) { o.Strength = -5 }), "Strength = -5"},
		{"strength at the float32 ceiling", with(func(o *arw2uhdr.Options) { o.Strength = 128 }), "Strength = 128"},
		{"strength just under it", with(func(o *arw2uhdr.Options) { o.Strength = 127.999 }), ""},
		{"strength NaN", with(func(o *arw2uhdr.Options) { o.Strength = math.NaN() }), "Strength is NaN"},
		{"strength Inf", with(func(o *arw2uhdr.Options) { o.Strength = inf }), "Strength is +Inf"},
		{"threshold above the luma domain", with(func(o *arw2uhdr.Options) { o.Threshold = 9 }), "Threshold = 9"},
		{"threshold at 1 disables the boost, legally", with(func(o *arw2uhdr.Options) { o.Threshold = 1 }), ""},
		{"threshold NaN", with(func(o *arw2uhdr.Options) { o.Threshold = math.NaN() }), "Threshold is NaN"},
		{"ramp width negative", with(func(o *arw2uhdr.Options) { o.RampWidth = -0.1 }), "RampWidth = -0.1"},
		{"max boost negative", with(func(o *arw2uhdr.Options) { o.MaxBoost = -1 }), "MaxBoost = -1"},
		{"max boost zero", with(func(o *arw2uhdr.Options) { o.MaxBoost = 0 }), "MaxBoost = 0"},
		{"chroma above 1", with(func(o *arw2uhdr.Options) { o.Chroma = 1.5 }), "Chroma = 1.5"},
		{"boost curve negative", with(func(o *arw2uhdr.Options) { o.BoostCurve = -1 }), "BoostCurve = -1"},
		{"raw lift negative", with(func(o *arw2uhdr.Options) { o.RawLift = -1 }), "RawLift = -1"},
		{"gain-map scale zero", with(func(o *arw2uhdr.Options) { o.GainMapScale = 0 }), "GainMapScale = 0"},
		{"gain-map scale past a 1x1 map", with(func(o *arw2uhdr.Options) { o.GainMapScale = 1 << 17 }), "GainMapScale = 131072"},
		{"gain-map quality 0 selects the default", with(func(o *arw2uhdr.Options) { o.GainMapQuality = 0 }), ""},
		{"gain-map quality above 100", with(func(o *arw2uhdr.Options) { o.GainMapQuality = 101 }), "GainMapQuality = 101"},
		{"mode 99", with(func(o *arw2uhdr.Options) { o.Mode = arw2uhdr.HDRMode(99) }), "Mode = 99"},
		{"mode -1", with(func(o *arw2uhdr.Options) { o.Mode = arw2uhdr.HDRMode(-1) }), "Mode = -1"},
		{"lens 7", with(func(o *arw2uhdr.Options) { o.Lens = arw2uhdr.LensMode(7) }), "Lens = 7"},
		{"gain-map mode 3", with(func(o *arw2uhdr.Options) { o.GainMap = arw2uhdr.GainMapMode(3) }), "GainMap = 3"},
		{"demosaic -1", with(func(o *arw2uhdr.Options) { o.Demosaic = arw2uhdr.Demosaic(-1) }), "Demosaic = -1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.o.Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want an error naming %q", tc.want)
			}
			if !errors.Is(err, arw2uhdr.ErrInvalidOptions) {
				t.Errorf("Validate() = %v, does not wrap ErrInvalidOptions", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Validate() = %v, want a message naming %q", err, tc.want)
			}
		})
	}
}

// TestOptionsValidateReportsEveryProblemAtOnce: a joined error, not the first complaint, so a
// caller fixing a configuration is not made to rediscover it one run at a time.
func TestOptionsValidateReportsEveryProblemAtOnce(t *testing.T) {
	o := arw2uhdr.DefaultOptions()
	o.Strength, o.Threshold, o.MaxBoost = -5, math.NaN(), -1
	o.Mode, o.GainMapScale = arw2uhdr.HDRMode(99), 0
	err := o.Validate()
	if err == nil {
		t.Fatal("Validate() = nil")
	}
	for _, want := range []string{"Strength", "Threshold", "MaxBoost", "Mode", "GainMapScale"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("joined error omits %s:\n%v", want, err)
		}
	}
	if n := strings.Count(err.Error(), "\n") + 1; n != 5 {
		t.Errorf("joined error has %d lines, want one per problem (5):\n%v", n, err)
	}
}

// TestConvertRejectsInvalidOptionsWithoutTouchingTheInput closes A4's actual hole: New cannot
// return an error, so the check has to survive until Convert and fire before any work. The
// input paths here do not exist, so reaching the decoder would produce a StageDecode error
// instead — which is the failure mode this asserts against.
func TestConvertRejectsInvalidOptionsWithoutTouchingTheInput(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out.jpg")
	for _, tc := range []struct {
		name string
		o    arw2uhdr.Options
	}{
		{"zero value", arw2uhdr.Options{}},
		{"NaN threshold", func() arw2uhdr.Options {
			o := arw2uhdr.DefaultOptions()
			o.Threshold = math.NaN()
			return o
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := arw2uhdr.Input{ARW: "does-not-exist.arw", JPEG: "does-not-exist.jpg", Output: out}
			_, err := arw2uhdr.New(tc.o).Convert(context.Background(), in)
			if err == nil {
				t.Fatal("Convert() = nil error on invalid Options")
			}
			if !errors.Is(err, arw2uhdr.ErrInvalidOptions) {
				t.Fatalf("Convert() = %v, want ErrInvalidOptions", err)
			}
			var se *arw2uhdr.StageError
			if errors.As(err, &se) {
				t.Errorf("Convert() reached stage %q before validating", se.Stage)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("Convert() wrote %s despite invalid Options", out)
			}
		})
	}
}

// cancellingEncoder finishes a real encode and only then cancels, standing in for a caller who
// hits Ctrl-C while the container is being assembled. The stage itself succeeds, so nothing
// downstream of it learns about the cancellation unless Convert asks.
type cancellingEncoder struct {
	inner  arw2uhdr.UltraHDREncoder
	cancel context.CancelFunc
}

func (e cancellingEncoder) Encode(ctx context.Context, base []byte, sdr, hdr *arw2uhdr.Image) (arw2uhdr.EncodeResult, error) {
	res, err := e.inner.Encode(ctx, base, sdr, hdr)
	e.cancel()
	return res, err
}

// TestCancellationDuringEncodeLeavesNoOutput is review finding A5. Every stage checked ctx on
// entry and nothing checked it again, so a cancellation arriving during the longest step —
// the encode — was invisible: Convert wrote the file and returned a nil error. The review
// measured a 10,642,129-byte Ultra HDR left on disk by a conversion the caller had cancelled,
// which --skip-existing would then treat as done.
func TestCancellationDuringEncodeLeavesNoOutput(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	out := filepath.Join(dir, "out.jpg")
	const W, H = 64, 64
	const clipRow = 0.75
	writeRampJPEG(t, jpg, W, H, clipRow)

	o := arw2uhdr.DefaultOptions()
	o.Register = false
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	conv := arw2uhdr.New(o)
	conv.Decoder = rampDecoder{w: W, h: H, headrm: 4.0, clipRow: clipRow}
	conv.Corrector = identityCorrector{}
	conv.Encoder = cancellingEncoder{inner: conv.Encoder, cancel: cancel}

	res, err := conv.Convert(ctx, arw2uhdr.Input{ARW: "unused.arw", JPEG: jpg, Output: out})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Convert() = (%v, %v), want a context.Canceled error", res, err)
	}
	if res != nil {
		t.Errorf("Convert() returned a Result alongside the cancellation: %+v", res)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("os.Stat(%s) = %v, want the output not to exist", out, err)
	}
	// The atomic write must not leave its scratch file behind either, on any exit path.
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() != "in.jpg" {
			t.Errorf("cancelled conversion left %s behind", e.Name())
		}
	}
}

// TestOutputIsWrittenAtomically: the destination is never observed truncated, and the scratch
// file is gone by the time Convert returns. os.WriteFile truncated the destination up front,
// so any failure after that point — cancellation, ENOSPC part-way through 13 MB, a kill —
// left a partial JPEG that --skip-existing would accept as finished.
func TestOutputIsWrittenAtomically(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	out := filepath.Join(dir, "out.jpg")
	const W, H = 64, 64
	const clipRow = 0.75
	writeRampJPEG(t, jpg, W, H, clipRow)

	// Pre-existing content at the destination, to prove it is replaced rather than truncated
	// and refilled: a failed run must leave the old file intact.
	if err := os.WriteFile(out, []byte("previous output"), 0o644); err != nil {
		t.Fatal(err)
	}

	o := arw2uhdr.DefaultOptions()
	o.Register = false
	conv := arw2uhdr.New(o)
	conv.Decoder = rampDecoder{w: W, h: H, headrm: 4.0, clipRow: clipRow}
	conv.Corrector = identityCorrector{}

	res, err := conv.Convert(context.Background(), arw2uhdr.Input{ARW: "unused.arw", JPEG: jpg, Output: out})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != res.OutputBytes {
		t.Errorf("on-disk size %d != reported %d", len(data), res.OutputBytes)
	}
	if err := ultrahdr.Verify(data); err != nil {
		t.Errorf("output is not a valid Ultra HDR: %v", err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() != "in.jpg" && e.Name() != "out.jpg" {
			t.Errorf("scratch file %s survived the write", e.Name())
		}
	}
	// The mode os.WriteFile would have produced, umask included.
	probe := filepath.Join(dir, "probe")
	if err := os.WriteFile(probe, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	pi, err := os.Stat(probe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(probe); err != nil {
		t.Fatal(err)
	}
	oi, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if oi.Mode().Perm() != pi.Mode().Perm() {
		t.Errorf("output mode %v, want %v (the umask must still apply)", oi.Mode().Perm(), pi.Mode().Perm())
	}
}

// TestCancellationBeforeRegistrationSkipsTheExpensiveInlineWork covers the two steps Convert
// runs itself rather than through a stage — the resize and the affine estimate. They were the
// only part of the pipeline with no cancellation check at all, and profiling put registration
// at 46% of wall clock, so a cancelled batch used to pay for one of those in full.
func TestCancellationBeforeRegistrationSkipsTheExpensiveInlineWork(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	out := filepath.Join(dir, "out.jpg")
	const W, H = 64, 64
	writeRampJPEG(t, jpg, W, H, 0.75)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	o := arw2uhdr.DefaultOptions() // Register stays on: it is the step being skipped
	conv := arw2uhdr.New(o)
	conv.Decoder = rampDecoder{w: W, h: H, headrm: 4.0, clipRow: 0.75}
	// The corrector runs between the decode and the inline block, so cancelling here lands
	// the pipeline exactly at the resize with no stage boundary left to catch it.
	conv.Corrector = cancellingCorrector{cancel: cancel}
	conv.Renderer = failingRenderer{}

	_, err := conv.Convert(ctx, arw2uhdr.Input{ARW: "unused.arw", JPEG: jpg, Output: out})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Convert() = %v, want context.Canceled from the inline block", err)
	}
	if errors.Is(err, errRendererReached) {
		t.Error("Convert() ran registration and the renderer after cancellation")
	}
}

type cancellingCorrector struct{ cancel context.CancelFunc }

func (c cancellingCorrector) Correct(_ context.Context, img *arw2uhdr.Image, _ string) (*arw2uhdr.Image, error) {
	c.cancel()
	return img, nil
}

var errRendererReached = errors.New("renderer reached")

type failingRenderer struct{}

func (failingRenderer) Render(context.Context, *arw2uhdr.Image, *arw2uhdr.Image) (*arw2uhdr.Image, error) {
	return nil, errRendererReached
}
