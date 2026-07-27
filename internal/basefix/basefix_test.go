package basefix

import (
	"bytes"
	"image"
	"image/jpeg"
	"math"
	"testing"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/imaging"
)

// --- the tone curve ---------------------------------------------------------------------

// TestShoulderIsIdentityBelowKnee is the guarantee the "do no harm" claim rests on. Below
// the knee the curve must not merely be close to the identity, it must be it: any deviation
// there is applied to the whole midtone range of every frame.
func TestShoulderIsIdentityBelowKnee(t *testing.T) {
	for _, top := range []float64{1.0, 1.05, 1.5, 2.5, 4.0} {
		sh := newShoulder(0.78, top)
		for e := 0.0; e <= 0.78; e += 0.001 {
			if got := sh.apply(e); got != e {
				t.Fatalf("top=%.2f: apply(%v) = %v, want the input back unchanged", top, e, got)
			}
		}
	}
}

// TestShoulderJoinsWithSlopeOne checks the property that makes the roll-off invisible. A
// curve that is merely continuous at the knee still shows a crease: the gradient changes,
// and the eye finds gradient discontinuities in smooth gradations very easily.
func TestShoulderJoinsWithSlopeOne(t *testing.T) {
	const h = 1e-7
	for _, top := range []float64{1.05, 1.3, 2.0, 3.0} {
		for _, knee := range []float64{0.5, 0.7, 0.78, 0.9} {
			sh := newShoulder(knee, top)
			slope := (sh.apply(knee+h) - sh.apply(knee)) / h
			if math.Abs(slope-1) > 1e-3 {
				t.Errorf("knee=%.2f top=%.2f: slope just above the knee is %.6f, want 1",
					knee, top, slope)
			}
		}
	}
}

// TestShoulderReachesOneAtTop pins the other end. A curve that arrives at 1.0 early wastes
// the range it was given; one that never arrives leaves code values unreachable, which is
// visible as a highlight that will not go white.
func TestShoulderReachesOneAtTop(t *testing.T) {
	for _, top := range []float64{1.05, 1.3, 2.0, 3.0, 4.0} {
		sh := newShoulder(0.78, top)
		if got := sh.apply(top); math.Abs(got-1) > 1e-9 {
			t.Errorf("top=%.2f: apply(top) = %.9f, want 1", top, got)
		}
		if got := sh.apply(top * 2); got != 1 {
			t.Errorf("top=%.2f: apply(2*top) = %v, want it clamped to 1", top, got)
		}
	}
}

// TestShoulderIsMonotone is the anti-artifact property. If the curve ever decreased, a
// brighter part of the scene would render darker than a dimmer part next to it, and every
// blown region would grow a visible rim — which is exactly the failure an earlier design
// here produced.
func TestShoulderIsMonotone(t *testing.T) {
	for _, top := range []float64{1.0, 1.02, 1.3, 2.0, 4.0} {
		sh := newShoulder(0.78, top)
		prev := sh.apply(0)
		for e := 0.0; e <= 5.0; e += 0.0005 {
			v := sh.apply(e)
			if v < prev-1e-12 {
				t.Fatalf("top=%.2f: apply is not monotone at e=%.4f (%.9f after %.9f)",
					top, e, v, prev)
			}
			prev = v
		}
	}
}

// TestShoulderSpendsRangeOnSceneThatExists is the measured reason for choosing this curve
// over the pure-power alternative. Both meet the knee with slope 1 and reach 1 at top; they
// differ in how they distribute the output range across the input, and the power curve
// gives almost all of it to the bottom half, leaving the brightest half of the recovered
// scene squeezed into a few code values.
func TestShoulderSpendsRangeOnSceneThatExists(t *testing.T) {
	const knee, top = 0.78, 1.7
	sh := newShoulder(knee, top)
	p := (top - knee) / (1 - knee)
	powerAt := func(e float64) float64 {
		x := (e - knee) / (top - knee)
		return knee + (1-knee)*(1-math.Pow(1-x, p))
	}
	mid := (knee + top) / 2
	upperHalf := func(f func(float64) float64) float64 { return (f(top) - f(mid)) * 255 }

	got := upperHalf(sh.apply)
	pow := upperHalf(powerAt)
	if got <= pow {
		t.Errorf("this curve gives the upper half of the scene %.1f code values and the "+
			"power curve %.1f; the whole reason for the swap was the other way round",
			got, pow)
	}
	t.Logf("upper half of [knee, top] gets %.1f code values here vs %.1f under the "+
		"pure-power curve", got, pow)
}

// TestShoulderDegeneratesToIdentity covers the common case: most neighbourhoods of most
// frames have nothing above white, and there the curve must do nothing at all rather than
// something small.
func TestShoulderDegeneratesToIdentity(t *testing.T) {
	for _, top := range []float64{0.0, 0.5, 1.0} {
		sh := newShoulder(0.78, top)
		if !sh.flat {
			t.Errorf("top=%.2f should give the degenerate curve", top)
		}
		for e := 0.0; e <= 1.0; e += 0.01 {
			if got := sh.apply(e); math.Abs(got-e) > 1e-12 {
				t.Errorf("top=%.2f: apply(%.2f) = %v, want the identity", top, e, got)
			}
		}
		if got := sh.apply(1.5); got != 1 {
			t.Errorf("top=%.2f: apply(1.5) = %v, want 1", top, got)
		}
		if sh.headroom() != 0 {
			t.Errorf("top=%.2f: headroom %.4f, want 0", top, sh.headroom())
		}
	}
}

// --- the low-resolution fields ----------------------------------------------------------

// TestFillExtrapolatesIntoHoles is the property that lets a blown region be repaired at
// all. There is no measurement inside one by definition, so the correction there has to
// come from its boundary, and it has to arrive at a cost that does not grow with the hole.
func TestFillExtrapolatesIntoHoles(t *testing.T) {
	const w, h, scale = 256, 256, 8
	a := newAccumulator(w, h, scale)
	// Measure a horizontal gradient everywhere except a large square hole.
	for y := 0; y < h; y += scale {
		for x := 0; x < w; x += scale {
			if x >= 64 && x < 192 && y >= 64 && y < 192 {
				continue
			}
			a.add(a.cell(x, y), 1+float64(x)/float64(w), float64(scale*scale))
		}
	}
	g := a.fill(minWeightFrac*scale*scale, 1)
	for _, v := range g.v {
		if v <= 0 || math.IsNaN(v) {
			t.Fatalf("fill left an unusable value %v; every cell must be defined", v)
		}
	}
	// The centre of the hole is 64 px from every boundary, so its value should sit inside
	// the range the surrounding boundary carries rather than fall back to the default.
	centre := g.at(128, 128)
	if centre < 1.2 || centre > 1.8 {
		t.Errorf("hole centre filled with %.3f; the boundary around it carries 1.25-1.75, "+
			"so the fill is not coming from the boundary", centre)
	}
	// And it must still track the gradient: the left of the hole lower than the right.
	if l, r := g.at(72, 128), g.at(184, 128); l >= r {
		t.Errorf("fill lost the gradient across the hole: left %.3f, right %.3f", l, r)
	}
}

// TestFillUsesFallbackWhenNothingWasMeasured covers the degenerate frame where no sample
// qualified anywhere. The field still has to be defined, and it has to be defined as "no
// correction" rather than as zero, which would drive every reconstruction to black.
func TestFillUsesFallbackWhenNothingWasMeasured(t *testing.T) {
	g := newAccumulator(64, 64, 8).fill(16, 1)
	for i, v := range g.v {
		if v != 1 {
			t.Fatalf("cell %d = %v with no measurements at all, want the fallback 1", i, v)
		}
	}
}

// TestDilateThenBlurIsAnUpperEnvelope is the invariant that keeps the tone curve's top
// above the levels it has to accommodate. Blurring a field of maxima lowers it, and a pixel
// above its own curve's top is clamped to white — the clipping the curve exists to remove,
// reintroduced by the smoothing.
func TestDilateThenBlurIsAnUpperEnvelope(t *testing.T) {
	const w, h, scale, blur = 512, 512, 8, 3
	// A single bright spike on a dim background: the hardest case for a blurred maximum.
	raw := newGrid(w, h, scale)
	for i := range raw.v {
		raw.v[i] = 0.9
	}
	raw.putMax(256, 256, 2.4)

	got := newGrid(w, h, scale)
	copy(got.v, raw.v)
	got.dilate(2*blur + 1)
	got.blur(blur)
	// The comparison carries a rounding tolerance because the box blur is a sum of floats:
	// averaging a window that is uniformly 2.4 returns 2.4 to within an ulp or two, not
	// bit-exactly. The invariant being pinned is the envelope, not the arithmetic.
	if v := got.at(256, 256); v < 2.4-1e-9 {
		t.Errorf("smoothed field reports %.9f at the spike, below the spike's own 2.40; "+
			"the pixel would be clamped flat by a curve topping out there", v)
	}

	// Without the dilation the same smoothing loses it, which is the bug being pinned.
	bad := newGrid(w, h, scale)
	copy(bad.v, raw.v)
	bad.blur(blur)
	if v := bad.at(256, 256); v >= 2.4 {
		t.Skip("the blur happens not to lower this spike; the invariant is untested here")
	}
}

// TestGridAtIsContinuous checks the read-back has no cell-boundary steps. The fields carry
// the correction applied to every repaired pixel, so a step in one is a visible edge in the
// output at an 8-pixel pitch.
func TestGridAtIsContinuous(t *testing.T) {
	const w, h, scale = 128, 128, 8
	g := newGrid(w, h, scale)
	for i := range g.v {
		g.v[i] = float64(i%g.w) * 0.1
	}
	prev := g.at(0, 64)
	for x := 1; x < w; x++ {
		v := g.at(x, 64)
		if math.Abs(v-prev) > 0.02 {
			t.Fatalf("step of %.4f between x=%d and x=%d; the field must vary smoothly",
				math.Abs(v-prev), x-1, x)
		}
		prev = v
	}
}

// TestAnchorGainsRecoverAKnownScaling is the calibration check. The anchor is what puts the
// RAW on the JPEG's scale; if it is wrong the whole reconstruction is wrong by that factor.
func TestAnchorGainsRecoverAKnownScaling(t *testing.T) {
	const w, h = 128, 128
	want := [3]float64{1.7, 1.4, 2.1}
	sdr, rawIm := imaging.New(w, h), imaging.New(w, h)
	for p := range w * h {
		// A mid-grey ramp inside the luma gate the anchor measures over.
		v := 0.2 + 0.5*float64(p%997)/997
		for c := range 3 {
			rawIm.Pix[p*3+c] = float32(v)
			sdr.Pix[p*3+c] = float32(v * want[c])
		}
	}
	got := anchorGains(sdr, rawIm)
	for c := range 3 {
		if math.Abs(got[c]-want[c]) > 0.02 {
			t.Errorf("channel %d: anchor gain %.4f, want %.4f", c, got[c], want[c])
		}
	}
}

// TestAnchorGainsIgnoreOutliers is why the anchor is a median. The shadows and the
// near-white shoulder both disagree with the midtones, and a mean over either moves the
// anchor enough to shift every reconstructed highlight.
func TestAnchorGainsIgnoreOutliers(t *testing.T) {
	const w, h = 128, 128
	sdr, rawIm := imaging.New(w, h), imaging.New(w, h)
	for p := range w * h {
		v := 0.2 + 0.5*float64(p%997)/997
		ratio := 1.5
		if p%5 == 0 { // a fifth of the frame lies wildly, in both directions
			ratio = 40
			if p%10 == 0 {
				ratio = 0.02
			}
		}
		for c := range 3 {
			rawIm.Pix[p*3+c] = float32(v)
			sdr.Pix[p*3+c] = float32(v * ratio)
		}
	}
	for c, g := range anchorGains(sdr, rawIm) {
		if math.Abs(g-1.5) > 0.05 {
			t.Errorf("channel %d: anchor gain %.4f with 20%% outliers, want ~1.5", c, g)
		}
	}
}

// --- end-to-end behaviour on synthetic frames --------------------------------------------

// synth builds a matched SDR/RAW pair from a linear scene, with the SDR clipped the way a
// camera clips it. scene is in linear light with 1.0 as the JPEG's white point, so values
// above 1 are what the RAW holds and the JPEG cannot.
func synth(t *testing.T, w, h int, scene func(x, y int) [3]float64) (jpegBytes []byte, sdr, rawIm *imaging.Image) {
	t.Helper()
	sdr, rawIm = imaging.New(w, h), imaging.New(w, h)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			v := scene(x, y)
			i := (y*w + x) * 3
			d := img.PixOffset(x, y)
			for c := range 3 {
				rawIm.Pix[i+c] = float32(v[c])
				code := code8(float64(color.SRGB.Encode(float32(math.Min(v[c], 1)))))
				img.Pix[d+c] = code
				// The linear SDR must be the linearisation of the *stored* code, exactly as
				// the converter's own is, or the test would be measuring quantisation.
				sdr.Pix[i+c] = color.SRGB.Decode(float32(code) / 255)
			}
			img.Pix[d+3] = 0xFF
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatalf("encoding the synthetic base: %v", err)
	}
	return buf.Bytes(), sdr, rawIm
}

func synthOptions() Options {
	o := DefaultOptions()
	o.Enabled = true
	o.Space = color.SRGB
	return o
}

// outCodes reads Apply's own stored codes back out of the result, without going through the
// codec, so a measurement of the reconstruction is not contaminated by 4:2:0 chroma
// subsampling.
func outCodes(t *testing.T, res Result, o Options) []uint8 {
	t.Helper()
	im := res.SDRLinear
	out := make([]uint8, len(im.Pix))
	for p := range len(im.Pix) / 3 {
		i := p * 3
		er, eg, eb := o.Space.EncodeFromWorking(im.Pix[i], im.Pix[i+1], im.Pix[i+2])
		out[i+0] = code8(float64(er))
		out[i+1] = code8(float64(eg))
		out[i+2] = code8(float64(eb))
	}
	return out
}

// TestSeamIsContinuousAcrossAClipBoundary is priority two, measured directly. A ramp that
// runs from well below the clipping point to well above it has a boundary in the JPEG where
// the codes stop moving; after reconstruction the output across that boundary must be
// monotone and step-free, because a visible seam is worse than the flat white it replaces.
func TestSeamIsContinuousAcrossAClipBoundary(t *testing.T) {
	const w, h = 512, 64
	// Linear ramp from 0.25 to 2.0: the JPEG clips at x where the value passes 1.0.
	base, sdr, rawIm := synth(t, w, h, func(x, _ int) [3]float64 {
		v := 0.25 + 1.75*float64(x)/float64(w-1)
		return [3]float64{v, v, v}
	})
	o := synthOptions()
	res, err := Apply(base, sdr, rawIm, o)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.Changed {
		t.Fatal("nothing changed on a ramp that clips over half its width")
	}
	codes := outCodes(t, res, o)

	row := h / 2
	var maxStep, maxDrop, drops, prevCode int
	prevCode = int(codes[(row*w)*3])
	for x := 1; x < w; x++ {
		c := int(codes[(row*w+x)*3])
		if c < prevCode {
			drops++
			maxDrop = max(maxDrop, prevCode-c)
		}
		maxStep = max(maxStep, c-prevCode)
		prevCode = c
	}
	// Monotone to within the quantiser, not bit-exactly monotone. The shoulder's top is a
	// local quantity, so along a ramp it rises with x; at fixed input a higher top compresses
	// slightly harder, and where that gradient briefly outruns the scene's own the rounded
	// code can sit one value low. Making it exactly monotone would mean a single global top,
	// which is the thing the local top exists to avoid. One code value is the quantisation
	// floor and an order of magnitude under the codec's own noise on the same file, so it is
	// not a seam; a drop of two or more would mean the curve itself had inverted.
	if maxDrop > 1 {
		t.Errorf("output drops by %d code values on a strictly increasing scene: the repair "+
			"inverted the ramp", maxDrop)
	}
	// The input ramp itself steps by at most a couple of codes per pixel in the dark end,
	// so anything much larger is a seam introduced by the repair.
	if maxStep > 3 {
		t.Errorf("largest single-pixel step across the ramp is %d code values; that is a "+
			"visible seam", maxStep)
	}
	// The point of the exercise: past the clipping point the input is a flat run of 255 and
	// the output must still be climbing.
	clipX := -1
	for x := range w {
		if int(codes[(row*w+x)*3]) > 0 && sdr.Pix[(row*w+x)*3] >= 1 {
			clipX = x
			break
		}
	}
	if clipX < 0 || clipX >= w-32 {
		t.Fatalf("the ramp did not clip early enough to measure anything (clipX=%d)", clipX)
	}
	lo, hi := int(codes[(row*w+clipX)*3]), int(codes[(row*w+w-1)*3])
	if hi-lo < 8 {
		t.Errorf("across the blown half of the ramp the output only spans %d code values "+
			"(%d..%d); the flat white was not replaced by structure", hi-lo, lo, hi)
	}
	t.Logf("ramp reconstructed monotonically to within %d code value (%d dips), largest "+
		"step %d; the clipped half spans codes %d..%d", maxDrop, drops, maxStep, lo, hi)
}

// TestPartiallyClippedPixelsKeepTheirHue is the hard and most common case, and the one a
// naive per-channel reconstruction fails. A saturated highlight clips its channels at
// different scene levels, so most clipped pixels have one or two channels pinned and the
// rest still carrying information; reconstructing each channel on its own moves them by
// different proportions and paints a magenta or cyan fringe around every blown region.
func TestPartiallyClippedPixelsKeepTheirHue(t *testing.T) {
	const w, h = 256, 256
	// A warm highlight: red saturates first, then green, and blue never does. The JPEG
	// therefore shows a cyan-deficient white core with a coloured fringe around it.
	ratio := [3]float64{1.0, 0.72, 0.38}
	base, sdr, rawIm := synth(t, w, h, func(x, y int) [3]float64 {
		dx, dy := float64(x-w/2)/float64(w/2), float64(y-h/2)/float64(h/2)
		r := math.Hypot(dx, dy)
		lvl := 2.6 * math.Exp(-3*r*r)
		return [3]float64{lvl * ratio[0], lvl * ratio[1], lvl * ratio[2]}
	})
	o := synthOptions()
	res, err := Apply(base, sdr, rawIm, o)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if res.Stats.PartlyClippedFrac <= 0 {
		t.Fatal("the synthetic highlight produced no partly-clipped pixels, so this test " +
			"is not exercising the case it exists for")
	}
	codes := outCodes(t, res, o)

	// Over the partly-clipped annulus, the reconstruction should hold the scene's own
	// channel ratios far better than the clipped input did. Measured as the spread of
	// (channel / max channel) in linear light against the scene's true ratio.
	var errBefore, errAfter float64
	var n int
	for p := range w * h {
		i := p * 3
		src := [3]float64{
			float64(color.SRGB.Decode(float32(0))), 0, 0,
		}
		for c := range 3 {
			src[c] = float64(sdr.Pix[i+c])
		}
		if code8(float64(color.SRGB.Encode(float32(src[0])))) < uint8(o.ClipCode) {
			continue // not clipped: nothing to reconstruct
		}
		if code8(float64(color.SRGB.Encode(float32(src[2])))) >= uint8(o.ClipCode) {
			continue // fully clipped: the hue is gone from the input entirely
		}
		got := [3]float64{
			float64(color.SRGB.Decode(float32(codes[i+0]) / 255)),
			float64(color.SRGB.Decode(float32(codes[i+1]) / 255)),
			float64(color.SRGB.Decode(float32(codes[i+2]) / 255)),
		}
		for c := 1; c < 3; c++ {
			errBefore += math.Abs(src[c]/math.Max(src[0], 1e-9) - ratio[c]/ratio[0])
			errAfter += math.Abs(got[c]/math.Max(got[0], 1e-9) - ratio[c]/ratio[0])
		}
		n += 2
	}
	if n == 0 {
		t.Fatal("no partly-clipped pixels found in the annulus")
	}
	errBefore /= float64(n)
	errAfter /= float64(n)
	t.Logf("mean channel-ratio error over %d partly-clipped samples: %.4f -> %.4f",
		n/2, errBefore, errAfter)
	if errAfter >= errBefore {
		t.Errorf("hue error did not improve (%.4f -> %.4f); a partly-clipped pixel "+
			"reconstructed channel-by-channel is what produces coloured fringes",
			errBefore, errAfter)
	}
}

// TestNoClippingIsAnExactPassthrough is the synthetic twin of the DSC00468 control, and it
// pins the property on any input rather than on one lucky file.
func TestNoClippingIsAnExactPassthrough(t *testing.T) {
	base, sdr, rawIm := synth(t, 128, 128, func(x, _ int) [3]float64 {
		v := 0.1 + 0.7*float64(x)/127
		return [3]float64{v, v * 0.9, v * 0.8}
	})
	res, err := Apply(base, sdr, rawIm, synthOptions())
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if res.Changed {
		t.Error("Changed on a frame with nothing at the clip point")
	}
	if res.SDRLinear != sdr || &res.JPEG[0] != &base[0] {
		t.Error("an unclipped frame must come back as the caller's own base and image")
	}
	if res.Stats.ClippedFrac != 0 {
		t.Errorf("ClippedFrac = %v on an unclipped frame", res.Stats.ClippedFrac)
	}
}

// TestSDRLinearMatchesTheStoredCodes is the gain-map correctness check, and the one whose
// failure would be invisible. The gain map is computed against Result.SDRLinear while the
// viewer sees Result.JPEG; if the two disagree, every highlight is off by the difference
// and nothing in the pipeline would report it.
func TestSDRLinearMatchesTheStoredCodes(t *testing.T) {
	const w, h = 192, 192
	base, sdr, rawIm := synth(t, w, h, func(x, y int) [3]float64 {
		dx, dy := float64(x-w/2)/float64(w/2), float64(y-h/2)/float64(h/2)
		lvl := 2.2 * math.Exp(-2.5*(dx*dx+dy*dy))
		return [3]float64{lvl, lvl * 0.85, lvl * 0.6}
	})
	o := synthOptions()
	o.Quality = 100
	res, err := Apply(base, sdr, rawIm, o)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.Changed {
		t.Fatal("nothing changed on a frame with a blown core")
	}
	// Re-quantising SDRLinear must reproduce exactly what Apply stored, which is what
	// makes it safe to hand to the gain map.
	want := quantise(res.SDRLinear, o)
	got := outCodes(t, res, o)
	for p := range w * h {
		d := want.PixOffset(p%w, p/w)
		for c := range 3 {
			if got[p*3+c] != want.Pix[d+c] {
				t.Fatalf("pixel %d channel %d: SDRLinear quantises to %d but Apply stored %d",
					p, c, got[p*3+c], want.Pix[d+c])
			}
		}
	}
	if res.SDRLinear.W != w || res.SDRLinear.H != h {
		t.Errorf("SDRLinear is %dx%d, want %dx%d", res.SDRLinear.W, res.SDRLinear.H, w, h)
	}
}

// TestUnchangedPixelsAreBitIdentical checks the copy-through path. Pixels outside the
// repair must come back as the caller's own float32 values, not as a round trip that
// happens to land on the same number.
func TestUnchangedPixelsAreBitIdentical(t *testing.T) {
	const w, h = 192, 192
	base, sdr, rawIm := synth(t, w, h, func(x, y int) [3]float64 {
		dx, dy := float64(x-w/2)/float64(w/2), float64(y-h/2)/float64(h/2)
		lvl := 0.05 + 2.4*math.Exp(-14*(dx*dx+dy*dy))
		return [3]float64{lvl, lvl * 0.9, lvl * 0.75}
	})
	before := make([]float32, len(sdr.Pix))
	copy(before, sdr.Pix)
	o := synthOptions()
	res, err := Apply(base, sdr, rawIm, o)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.Changed {
		t.Fatal("nothing changed on a frame with a blown core")
	}
	// The input must not have been written through.
	for i := range sdr.Pix {
		if sdr.Pix[i] != before[i] {
			t.Fatalf("Apply modified the caller's input image at index %d", i)
		}
	}
	var same, differ int
	for p := range w * h {
		i := p * 3
		eq := true
		for c := range 3 {
			if res.SDRLinear.Pix[i+c] != sdr.Pix[i+c] {
				eq = false
			}
		}
		if eq {
			same++
		} else {
			differ++
		}
	}
	if same == 0 {
		t.Error("every pixel changed; the copy-through path is not being taken at all")
	}
	t.Logf("%d pixels bit-identical, %d changed", same, differ)
}

// --- inputs and metadata ------------------------------------------------------------------

// TestCarrySegmentsKeepsEXIFAndDropsMPF pins the two halves of the metadata decision.
func TestCarrySegmentsKeepsEXIFAndDropsMPF(t *testing.T) {
	app1 := append([]byte{0xFF, 0xE1, 0x00, 0x10, 'E', 'x', 'i', 'f', 0, 0}, make([]byte, 8)...)
	app2 := append([]byte{0xFF, 0xE2, 0x00, 0x0C, 'M', 'P', 'F', 0}, make([]byte, 6)...)
	com := []byte{0xFF, 0xFE, 0x00, 0x05, 'a', 'b', 'c'}
	src := []byte{0xFF, 0xD8}
	src = append(src, app1...)
	src = append(src, app2...)
	src = append(src, com...)
	src = append(src, 0xFF, 0xDB, 0x00, 0x04, 0x00, 0x00) // DQT: a coding marker, stops the walk

	segs, dropped, err := carrySegments(src)
	if err != nil {
		t.Fatalf("carrySegments: %v", err)
	}
	if len(segs) != 2 || !bytes.Equal(segs[0], app1) || !bytes.Equal(segs[1], com) {
		t.Fatalf("carried %d segments, want the APP1 and the COM verbatim", len(segs))
	}
	if len(dropped) != 1 || dropped[0] != "APP2/MPF" {
		t.Errorf("dropped = %v, want exactly the MPF segment named", dropped)
	}

	// And the splice must put them back where a decoder will find them.
	out, err := spliceSegments([]byte{0xFF, 0xD8, 0xFF, 0xDB, 0x00, 0x04, 0, 0}, segs)
	if err != nil {
		t.Fatalf("spliceSegments: %v", err)
	}
	if !bytes.Equal(out[:2], []byte{0xFF, 0xD8}) {
		t.Error("spliced output does not start with SOI")
	}
	if !bytes.Equal(out[2:2+len(app1)], app1) {
		t.Error("the first carried segment is not immediately after SOI")
	}
	round, _, err := carrySegments(out)
	if err != nil {
		t.Fatalf("re-walking the spliced file: %v", err)
	}
	if len(round) != 2 {
		t.Errorf("the spliced file walks back to %d segments, want 2", len(round))
	}
}

// TestCarrySegmentsRejectsGarbage keeps a malformed base from being silently turned into a
// file with no metadata.
func TestCarrySegmentsRejectsGarbage(t *testing.T) {
	for name, in := range map[string][]byte{
		"empty":          {},
		"not a JPEG":     {'P', 'N', 'G'},
		"no marker":      {0xFF, 0xD8, 0x12, 0x34},
		"truncated":      {0xFF, 0xD8, 0xFF, 0xE1},
		"absurd length":  {0xFF, 0xD8, 0xFF, 0xE1, 0x7F, 0xFF, 0x00},
		"length below 2": {0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x01, 0x00},
		"length exactly 2": {0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0x02, 0xFF, 0xDB,
			0x00, 0x04, 0x00, 0x00},
	} {
		_, _, err := carrySegments(in)
		if name == "length exactly 2" {
			if err != nil {
				t.Errorf("%s: a zero-payload segment is legal, got %v", name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: accepted, want an error", name)
		}
	}
}

// TestApplyRejectsUnusableInput checks the guards. Each of these would otherwise produce a
// plausible-looking file that is quietly wrong.
func TestApplyRejectsUnusableInput(t *testing.T) {
	base, sdr, rawIm := synth(t, 32, 32, func(_, _ int) [3]float64 {
		return [3]float64{1.5, 1.2, 0.9}
	})
	o := synthOptions()

	if _, err := Apply([]byte("not a jpeg"), sdr, rawIm, o); err == nil {
		t.Error("a non-JPEG base was accepted")
	}
	if _, err := Apply(base, nil, rawIm, o); err == nil {
		t.Error("a nil SDR image was accepted")
	}
	if _, err := Apply(base, sdr, nil, o); err == nil {
		t.Error("a nil RAW image was accepted")
	}
	if _, err := Apply(base, sdr, imaging.New(16, 16), o); err == nil {
		t.Error("mismatched dimensions were accepted; that is a caller who skipped " +
			"registration, not something to resize around")
	}
	bad := o
	bad.Space = color.Unknown
	if _, err := Apply(base, sdr, rawIm, bad); err == nil {
		t.Error("an unknown colour space was accepted; assuming sRGB there silently " +
			"applies the wrong transfer function to every recovered highlight")
	}
	// Disabled must not validate anything: the whole point is that the call is free.
	off := o
	off.Enabled = false
	if _, err := Apply([]byte("not a jpeg"), nil, nil, off); err != nil {
		t.Errorf("a disabled call must be inert, got %v", err)
	}
}

// TestDefaultOptionsAreSane guards the values the rest of the package reasons about.
func TestDefaultOptionsAreSane(t *testing.T) {
	o := DefaultOptions()
	if o.Enabled {
		t.Error("DefaultOptions must be off: enabling it changes the output image")
	}
	o.normalize()
	if o.Knee <= 0 || o.Knee >= 1 {
		t.Errorf("Knee %.3f is outside (0,1)", o.Knee)
	}
	if o.ClipCode < 250 || o.ClipCode > 255 {
		t.Errorf("ClipCode %d is not near white", o.ClipCode)
	}
	if o.HeadroomLo > o.HeadroomHi || o.DesatLo > o.DesatHi {
		t.Error("a smoothstep gate has its edges the wrong way round")
	}
	if o.RatioScale < 1 || o.Quality < 1 || o.Quality > 100 {
		t.Errorf("RatioScale %d / Quality %d out of range", o.RatioScale, o.Quality)
	}
}

// TestCode8RoundsHalfUp pins the quantisation the whole package shares with the rest of the
// pipeline; an off-by-one here is an off-by-one in every stored pixel.
func TestCode8RoundsHalfUp(t *testing.T) {
	cases := map[float64]uint8{
		-1: 0, 0: 0, 1: 255, 2: 255,
		0.5:           128,
		1.0 / 255.0:   1,
		0.4 / 255.0:   0,
		0.5 / 255.0:   1,
		254.4 / 255.0: 254,
		254.6 / 255.0: 255,
	}
	for in, want := range cases {
		if got := code8(in); got != want {
			t.Errorf("code8(%v) = %d, want %d", in, got, want)
		}
	}
}
