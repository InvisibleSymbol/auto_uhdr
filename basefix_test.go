package arw2uhdr_test

import (
	"bytes"
	"context"
	"image"
	stdcolor "image/color"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/invis/arw2uhdr"
)

// The tests in this file are about one hazard and one hazard only: a [arw2uhdr.BaseFixer]
// returns two things that describe the same picture — new base JPEG bytes and the linear
// image those bytes decode to — and the pipeline has to carry BOTH forward. Dropping either
// half produces a file that opens, verifies, and is wrong by a fixed number of stops, with
// nothing in it recording that anything happened.
//
// The arithmetic, so the assertions below are checkable by hand rather than by trust. Write
// H for the HDR rendition, S for the base's linearisation and k for the stops of darkening
// the fixer applied, so S_new = S_old * 2^-k. A gain map stores g = H/S, and a player
// reconstructs by multiplying the base it finds in the file by the gain it finds beside it.
//
//   - both halves carried:  file has S_new and g = H/S_new  ->  S_new * H/S_new = H. Right.
//   - linear half dropped:  file has S_new and g = H/S_old  ->  S_new * H/S_old = H * 2^-k.
//     The darkening lands twice: once in the base, once again through a map that still
//     divides by the old, brighter base. k is BaseFixStats.ExtraGainStopsMax, measured at
//     0.47-0.67 stops on this project's samples.
//   - JPEG half dropped:    file has S_old and g = H/S_new  ->  S_old * H/S_new = H * 2^+k,
//     the same mistake mirrored, and an SDR viewer additionally sees the unrepaired base.
//
// Both dropped halves are exercised. The measurement they turn on is the gain map's declared
// MaxLog2: with H held fixed and S uniformly darkened, every gain doubles per stop, so the
// map's peak must move by exactly k. It does not move at all if the linear half was dropped,
// which is precisely the silent failure.

// fixedHDRRenderer returns the same HDR rendition regardless of its inputs.
//
// A real renderer derives H from the base it is given, so darkening the base would move H
// too and the gain map's peak would be the sum of two effects. Pinning H makes the gain map
// a function of exactly one thing — which SDR image the encoder was handed — which is the
// thing under test.
type fixedHDRRenderer struct{ level float32 }

func (r fixedHDRRenderer) Render(_ context.Context, sdrLinear, _ *arw2uhdr.Image) (*arw2uhdr.Image, error) {
	out, err := arw2uhdr.NewImage(sdrLinear.W, sdrLinear.H)
	if err != nil {
		return nil, err
	}
	for i := range out.Pix {
		out.Pix[i] = r.level
	}
	return out, nil
}

// darkeningFixer is the smallest thing that is honestly a BaseFixer: it darkens the base by
// a known number of stops and returns the re-encoded JPEG together with the linear image
// that matches it. dropLinear and dropJPEG make it return a mismatched pair on purpose, so
// the tests can check that a mismatch is detectable at all before asserting that the
// pipeline does not produce one.
type darkeningFixer struct {
	t          *testing.T
	stops      float64
	dropLinear bool // return the caller's own linear image, as if the repair never happened
	dropJPEG   bool // return the caller's own JPEG bytes, likewise

	inLinear  *arw2uhdr.Image // what the pipeline handed in
	outLinear *arw2uhdr.Image // what this fixer handed back
	outJPEG   []byte
}

func (f *darkeningFixer) FixBase(_ context.Context, baseJPEG []byte, sdrLinear, _ *arw2uhdr.Image) (arw2uhdr.BaseFix, error) {
	f.t.Helper()
	f.inLinear = sdrLinear

	scale := float32(math.Exp2(-f.stops))
	dark := sdrLinear.Clone()
	for i := range dark.Pix {
		dark.Pix[i] *= scale
	}
	// Re-encode so the returned bytes really are a picture of the returned samples. Nothing
	// in the pipeline decodes them again, but a fixture that lied here would make the JPEG
	// half of the assertion meaningless.
	jp := encodeLinearJPEG(f.t, dark)

	f.outLinear, f.outJPEG = dark, jp
	fix := arw2uhdr.BaseFix{
		JPEG:      jp,
		SDRLinear: dark,
		Stats: arw2uhdr.BaseFixStats{
			Changed:           true,
			ExtraGainStopsMax: f.stops,
			BytesBefore:       len(baseJPEG),
			BytesAfter:        len(jp),
		},
	}
	if f.dropLinear {
		fix.SDRLinear = sdrLinear
	}
	if f.dropJPEG {
		fix.JPEG = baseJPEG
	}
	return fix, nil
}

// encodeLinearJPEG writes im, which holds linear light, as an sRGB-encoded JPEG.
func encodeLinearJPEG(t *testing.T, im *arw2uhdr.Image) []byte {
	t.Helper()
	rgba := image.NewRGBA(image.Rect(0, 0, im.W, im.H))
	for y := range im.H {
		for x := range im.W {
			r, g, b := im.At(x, y)
			rgba.Set(x, y, stdcolor.RGBA{code8(r), code8(g), code8(b), 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, rgba, &jpeg.Options{Quality: 98}); err != nil {
		t.Fatalf("encode fixture JPEG: %v", err)
	}
	return buf.Bytes()
}

func code8(v float32) uint8 {
	return uint8(math.Round(255 * math.Max(0, math.Min(1, srgbEncode(float64(v))))))
}

// capturingEncoder records the pair the pipeline actually handed to the encode stage and
// then does the real encode, so the assertions can be made on the handoff itself as well as
// on the numbers that come out the far end.
type capturingEncoder struct {
	inner   arw2uhdr.UltraHDREncoder
	gotJPEG []byte
	gotSDR  *arw2uhdr.Image
	gotHDR  *arw2uhdr.Image
}

func (e *capturingEncoder) Encode(ctx context.Context, baseJPEG []byte, sdrLinear, hdrLinear *arw2uhdr.Image) (arw2uhdr.EncodeResult, error) {
	e.gotJPEG, e.gotSDR, e.gotHDR = baseJPEG, sdrLinear, hdrLinear
	return e.inner.Encode(ctx, baseJPEG, sdrLinear, hdrLinear)
}

// basefixOptions is a configuration in which the gain map's peak is a clean function of the
// HDR/SDR ratio: no neutralization to reshape the highlights, no binning, and a boost
// ceiling well clear of anything these fixtures ask for, so nothing is clamped.
func basefixOptions() arw2uhdr.Options {
	o := arw2uhdr.DefaultOptions()
	o.Register = false
	o.NoNeutralize = true
	o.GainMapScale = 1
	o.MaxBoost = 8
	return o
}

// runWithFixer converts a fixed synthetic pair with the given fixer (nil for none) and
// returns the result, the encoder's captured inputs, and the source JPEG's bytes.
func runWithFixer(t *testing.T, fixer arw2uhdr.BaseFixer) (*arw2uhdr.Result, *capturingEncoder, []byte) {
	t.Helper()
	const W, H = 48, 32
	dir := t.TempDir()
	jpgPath := filepath.Join(dir, "in.jpg")
	outPath := filepath.Join(dir, "out.jpg")

	// A mid-grey base, uniform so that "the map's peak" and "the map everywhere" are the
	// same statement and one number characterises the whole comparison.
	mid, err := arw2uhdr.NewImage(W, H)
	if err != nil {
		t.Fatal(err)
	}
	for i := range mid.Pix {
		mid.Pix[i] = 0.25
	}
	srcJPEG := encodeLinearJPEG(t, mid)
	if err := os.WriteFile(jpgPath, srcJPEG, 0o644); err != nil {
		t.Fatal(err)
	}

	o := basefixOptions()
	conv := arw2uhdr.New(o)
	conv.Decoder = fakeDecoder{w: W, h: H}
	conv.Corrector = identityCorrector{}
	conv.Renderer = fixedHDRRenderer{level: 1.0}
	conv.BaseFixer = fixer
	enc := &capturingEncoder{inner: arw2uhdr.NewGoEncoder(o)}
	conv.Encoder = enc

	res, err := conv.Convert(context.Background(), arw2uhdr.Input{ARW: "unused.arw", JPEG: jpgPath, Output: outPath})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if res.GainMap == nil {
		t.Fatal("Result.GainMap is nil: the default encoder is supposed to always fill it in")
	}
	return res, enc, srcJPEG
}

// peakStops is the largest boost the map declares, across channels.
func peakStops(gm *arw2uhdr.GainMap) float64 {
	m := gm.Metadata.MaxLog2
	return max(m[0], m[1], m[2])
}

// predictedPeakDelta is how far the map's peak must move when a uniform base at sdr is
// darkened by k stops and the HDR rendition is held fixed.
//
// It is not k, and the difference is not slop. A gain map stores (H+offHDR)/(S+offSDR), the
// epsilons being there so that black does not divide by zero; the HDR one cancels in the
// ratio of two maps but the SDR one does not, so the peak moves by
// log2((S+off)/(S*2^-k+off)), which approaches k only as S grows large against off. At the
// default offset of 1/64 and a quarter-grey base that is 0.918 stops for a 1-stop repair —
// close enough to k to be mistaken for it, far enough to make a hardcoded k a flaky test.
// Predicting it exactly is also a sharper assertion: a tolerance wide enough to absorb the
// epsilon would be wide enough to hide a real error of the same size.
func predictedPeakDelta(sdr, offSDR, k float64) float64 {
	return math.Log2((sdr + offSDR) / (sdr*math.Exp2(-k) + offSDR))
}

// TestBaseFixDoubleApplicationIsCaught is the regression [arw2uhdr.BaseFixer]'s
// documentation names. See the file comment for the arithmetic.
func TestBaseFixDoubleApplicationIsCaught(t *testing.T) {
	const stops = 1.0

	control, _, _ := runWithFixer(t, nil)
	base := peakStops(control.GainMap)
	if control.BaseFix != nil {
		t.Errorf("no fixer was installed but Result.BaseFix is %+v", *control.BaseFix)
	}

	fixer := &darkeningFixer{t: t, stops: stops}
	fixed, enc, _ := runWithFixer(t, fixer)
	got := peakStops(fixed.GainMap)

	// The handoff itself: the encoder must have been given the fixer's own two halves, not
	// the pipeline's pre-repair ones. Identity, not equality — the pipeline passes them
	// straight through, and anything that copies here has changed something worth noticing.
	if enc.gotSDR != fixer.outLinear {
		t.Errorf("the encoder was handed a different linear image than the fixer returned "+
			"(%p vs %p): the gain map is being computed from the wrong base", enc.gotSDR, fixer.outLinear)
	}
	if !bytes.Equal(enc.gotJPEG, fixer.outJPEG) {
		t.Errorf("the encoder was handed %d base bytes, the fixer returned %d: the repaired "+
			"base is not the one going into the file", len(enc.gotJPEG), len(fixer.outJPEG))
	}
	if fixer.inLinear == fixer.outLinear {
		t.Fatal("fixture bug: the fixer returned its own input, so this test cannot tell the two apart")
	}

	// The consequence, in stops. Darkening the base with the HDR rendition held fixed must
	// raise every stored gain by the same amount, and it is exactly predictable.
	want := predictedPeakDelta(float64(fixer.inLinear.Pix[0]), control.GainMap.Metadata.OffsetSDR[0], stops)
	if delta := got - base; math.Abs(delta-want) > 1e-3 {
		t.Errorf("gain map peak moved %.4f stops (from %.4f to %.4f) after a %.1f-stop base "+
			"repair, want %.4f: a map that does not follow the repaired base leaves a player "+
			"multiplying the darker base by the brighter base's gains, so the repair lands "+
			"twice and the highlights come back that much too dark",
			delta, base, got, stops, want)
	}
	if fixed.BaseFix == nil {
		t.Fatal("Result.BaseFix is nil after the stage ran: the trade it made is unreportable")
	}
	if fixed.BaseFix.ExtraGainStopsMax != stops {
		t.Errorf("Result.BaseFix.ExtraGainStopsMax = %v, want %v", fixed.BaseFix.ExtraGainStopsMax, stops)
	}
	t.Logf("gain map peak %.4f -> %.4f stops for a %.1f-stop repair (delta %.4f, predicted %.4f)",
		base, got, stops, got-base, want)
}

// TestDroppingEitherHalfOfBaseFixIsDetectable is the other half of the argument. The test
// above asserts the pipeline gets this right; on its own that proves nothing unless getting
// it wrong would have been visible. These two fixers are the two ways to get it wrong, and
// both move the same number the test above pins.
func TestDroppingEitherHalfOfBaseFixIsDetectable(t *testing.T) {
	const stops = 1.0
	control, _, _ := runWithFixer(t, nil)
	base := peakStops(control.GainMap)

	for _, c := range []struct {
		name  string
		fix   *darkeningFixer
		wantK float64 // stops of darkening the map actually ends up describing
		why   string
	}{
		{
			name:  "linear half dropped",
			fix:   &darkeningFixer{t: t, stops: stops, dropLinear: true},
			wantK: 0,
			why: "the map still divides by the old base, so it declares the same boost it " +
				"would have without any repair — the file looks untouched and renders dark",
		},
		{
			name:  "jpeg half dropped",
			fix:   &darkeningFixer{t: t, stops: stops, dropJPEG: true},
			wantK: stops,
			why:   "the map follows the repaired base but the file carries the unrepaired one",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			res, enc, _ := runWithFixer(t, c.fix)
			got := peakStops(res.GainMap) - base
			want := predictedPeakDelta(float64(c.fix.inLinear.Pix[0]),
				control.GainMap.Metadata.OffsetSDR[0], c.wantK)
			if math.Abs(got-want) > 1e-3 {
				t.Errorf("peak moved %.4f stops, want %.4f", got, want)
			}
			// And the pair the encoder saw is genuinely mismatched, which is the state the
			// real pipeline must never reach.
			sameJPEG := bytes.Equal(enc.gotJPEG, c.fix.outJPEG)
			sameLinear := enc.gotSDR == c.fix.outLinear
			if sameJPEG && sameLinear {
				t.Fatal("fixture bug: nothing was actually dropped")
			}
			t.Logf("%s: peak %+.4f stops vs control — %s", c.name, got, c.why)
		})
	}
}

// TestBaseFixDefaultsOffAndPassesTheCameraJPEGThrough pins the decided policy. The repair
// changes 0.000%-9.947% of the frame on this project's samples and moves 0.81%-6.21% of
// never-clipped pixels by up to 22-27 codes; that trade is the caller's to make, so the
// default is off and the camera JPEG reaches the file byte-for-byte, which is this tool's
// whole premise.
func TestBaseFixDefaultsOffAndPassesTheCameraJPEGThrough(t *testing.T) {
	if arw2uhdr.DefaultOptions().BaseFix {
		t.Error("Options.BaseFix defaults to true: the repair is opt-in")
	}
	if c := arw2uhdr.New(arw2uhdr.DefaultOptions()); c.BaseFixer != nil {
		t.Errorf("New left Converter.BaseFixer = %T with the option off", c.BaseFixer)
	}
	o := arw2uhdr.DefaultOptions()
	o.BaseFix = true
	if c := arw2uhdr.New(o); c.BaseFixer == nil {
		t.Error("New left Converter.BaseFixer nil with the option on")
	}

	// Byte-for-byte, through the whole pipeline, with the default (off).
	res, enc, src := runWithFixer(t, nil)
	if res.BaseFix != nil {
		t.Error("Result.BaseFix is non-nil with no fixer installed")
	}
	if !bytes.Equal(enc.gotJPEG, src) {
		t.Errorf("the base reaching the encoder is %d bytes, the source JPEG is %d: with no "+
			"fixer the camera's own bytes must arrive untouched", len(enc.gotJPEG), len(src))
	}
}
