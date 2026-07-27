package hdrbuild

import (
	"errors"
	"math"
	"testing"

	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/imaging"
)

// goldenScene is the scene TestGoldenCurveV10 locks the rendition against: a luma ramp whose
// JPEG clips at x >= clipFrom while the RAW keeps climbing to 3.0. The clipped block is the
// point — the previous version of this test used raw == sdr everywhere, which made every golden
// number independent of the RAW. Measured: zeroing the whole RAW input left all seven samples
// bit-identical, so the test could not tell the recovery path from its absence.
//
// The RAW only ever reaches the output above RecoverLo (0.90 luma), so a scene that never clips
// exercises none of it.
func goldenScene(withRaw bool) (sdr, raw *imaging.Image) {
	const W, H = 256, 4
	const clipFrom = 214 // ~0.84 of the ramp: sdr saturates here, raw does not
	sdr, raw = imaging.New(W, H), imaging.New(W, H)
	for y := range H {
		for x := range W {
			i := (y*W + x) * 3
			t := float32(x) / float32(W-1)
			s, r := t, t
			if x >= clipFrom { // JPEG clipped flat; RAW still carries scene detail
				s = 1.0
				r = 1.0 + 2.0*float32(x-clipFrom)/float32(W-1-clipFrom)
			}
			if !withRaw {
				r = 0
			}
			for c := range 3 {
				sdr.Pix[i+c] = s
				raw.Pix[i+c] = r
			}
		}
	}
	return sdr, raw
}

// TestGoldenCurveV10 locks the tuned default rendition ("v10"). The expected
// outputs were captured from the validated build; a change here means the default
// HDR look moved, which must be a deliberate, reviewed decision — not a silent
// side effect of a refactor. Regenerate intentionally if the curve is retuned.
//
// The top three samples sit in the clipped block, so the RAW is load-bearing here: the control
// pass at the bottom fails the test if the RAW input stops reaching the output at all.
func TestGoldenCurveV10(t *testing.T) {
	sdr, raw := goldenScene(true)
	hdr, k, err := Compute(sdr, raw, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if k != [3]float64{1, 1, 1} {
		t.Fatalf("anchor gains drifted for raw==sdr in the midtones: %v", k)
	}
	// v11 regenerated deliberately. Two changes moved these numbers, both in the clipped block
	// (x >= 214) and nowhere else:
	//
	//   - The recovery gain now goes through gainLog2, so it carries that function's logEps
	//     floor. Worth 4e-5 relative (x=232: 5.308692 -> 5.308450) and it buys the recovery
	//     path the same NaN guard every other gain in the package already had.
	//   - MaxBoostStops now limits the TOTAL boost instead of only the display lift, so x=253
	//     — which asked for 1.537 stops of recovery plus 1.5 of lift = 3.037, past the 3.0
	//     ceiling — is cut to exactly 3.0 before the shoulder: 7.200730 -> 7.126116, i.e.
	//     0.015 stops of final value.
	golden := []struct {
		x    int
		want float32
	}{
		{25, 0.098039}, {76, 0.298039}, {128, 0.951051}, {166, 1.841251},
		{213, 2.362569}, {220, 3.656177}, {232, 5.308450}, {253, 7.126116},
	}
	for _, g := range golden {
		got := hdr.Pix[g.x*3]
		if math.Abs(float64(got-g.want)) > 1e-4 {
			t.Errorf("curve moved at x=%d: got %.6f want %.6f", g.x, got, g.want)
		}
	}

	// Control: the same scene with no RAW at all must NOT reproduce the golden values in the
	// clipped block. This is what makes the numbers above a test of the recovery path rather
	// than of the boost ramp alone.
	sdrNoRaw, noRaw := goldenScene(false)
	ctrl, _, err := Compute(sdrNoRaw, noRaw, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []int{220, 232, 253} {
		if math.Abs(float64(ctrl.Pix[x*3]-hdr.Pix[x*3])) < 1e-3 {
			t.Errorf("x=%d renders identically with and without the RAW (%.6f): the golden "+
				"values are not testing the recovery path", x, ctrl.Pix[x*3])
		}
	}
}

// fill makes a uniform SDR and a matching RAW (so anchor k≈1), at a given luma.
func pair(luma float32) (*imaging.Image, *imaging.Image) {
	W, H := 32, 32
	sdr := imaging.New(W, H)
	raw := imaging.New(W, H)
	for i := 0; i < W*H*3; i++ {
		sdr.Pix[i] = luma
		raw.Pix[i] = luma
	}
	return sdr, raw
}

// TestRawBoostGatesShadowsLiftsHighlights checks the three things ModeRawBoost promises: the
// clipped highlight comes back at the value the RAW measured, the shadow stays put despite a
// bright RAW sample there, and the midtone is untouched.
//
// The highlight assertion is TWO-SIDED on purpose. It used to be `hdr < 1.5` — a floor only —
// which passed for Strength 1, 2 and 4 alike (measured 2.00, 4.21 and 7.97 on this scene), so
// the test could not see a boost four times larger than the RAW justifies. That one-sided check
// is why the Strength coercion bug survived. Strength 1 means "exactly what the RAW says", so
// the assertion is now that the pixel lands ON the RAW value.
func TestRawBoostGatesShadowsLiftsHighlights(t *testing.T) {
	const W, H = 8, 6
	sdr := imaging.New(W, H)
	raw := imaging.New(W, H)
	set := func(im *imaging.Image, x, y int, v float32) {
		i := (y*W + x) * 3
		im.Pix[i], im.Pix[i+1], im.Pix[i+2] = v, v, v
	}
	for y := range H { // midtones: raw==sdr so the anchor k≈1
		for x := range W {
			set(sdr, x, y, 0.4)
			set(raw, x, y, 0.4)
		}
	}
	const rawHighlight = 2.0
	set(sdr, 0, 0, 0.95) // clipped highlight, RAW has headroom
	set(raw, 0, 0, rawHighlight)
	set(sdr, 1, 0, 0.20) // shadow with a bright/noisy RAW value
	set(raw, 1, 0, 1.5)

	o := DefaultOptions()
	o.Mode = ModeRawBoost
	o.Strength = 1
	o.Threshold = 0.5
	hdr, k, err := Compute(sdr, raw, o)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(k[0]-1) > 0.05 {
		t.Fatalf("anchor k=%v, want ~1", k)
	}
	// Strength 1 is a multiplier of exactly 1 on the measured RAW/JPEG ratio, so the recovered
	// highlight must land on the RAW value — not merely somewhere above the JPEG.
	if got := float64(hdr.Pix[0]); math.Abs(got-rawHighlight) > 0.05 {
		t.Errorf("clipped highlight = %.4f, want the RAW value %.2f at Strength 1", got, rawHighlight)
	}
	if s := hdr.Pix[(0*W+1)*3]; s > 0.25 { // shadow masked despite bright RAW
		t.Errorf("shadow got boosted (noise would leak): %v", s)
	}
	if m := hdr.Pix[(3*W+3)*3]; math.Abs(float64(m)-0.4) > 0.02 { // midtone untouched
		t.Errorf("midtone changed: %v", m)
	}

	// And the same pixel must track Strength in both directions: halving it must undershoot the
	// RAW value and doubling it must overshoot. A one-sided check cannot see the difference.
	o.Strength = 0.5
	half, _, err := Compute(sdr, raw, o)
	if err != nil {
		t.Fatal(err)
	}
	o.Strength = 2
	twice, _, err := Compute(sdr, raw, o)
	if err != nil {
		t.Fatal(err)
	}
	if float64(half.Pix[0]) >= rawHighlight {
		t.Errorf("Strength 0.5 reached %.4f, at or past the RAW value %.2f", half.Pix[0], rawHighlight)
	}
	if float64(twice.Pix[0]) <= rawHighlight {
		t.Errorf("Strength 2 reached only %.4f, not past the RAW value %.2f", twice.Pix[0], rawHighlight)
	}
}

// TestComputeRejectsMismatchedDimensions pins the fix for a crash that a library caller could not
// defend against. sdrLin and rawLin share one pixel offset, so a mismatch either indexes out of
// bounds — and it did so inside an imaging.ParallelBands worker, where the panic killed the whole
// process rather than unwinding to the caller's recover() — or, when the RAW is the larger image,
// silently rendered a misaligned frame and reported no error at all. Measured before the fix:
// exit status 2 with "panic: runtime error: index out of range [6144] with length 3072" for the
// first case, and a clean 32x32 result for the second.
func TestComputeRejectsMismatchedDimensions(t *testing.T) {
	fill := func(im *imaging.Image, v float32) *imaging.Image {
		for i := range im.Pix {
			im.Pix[i] = v
		}
		return im
	}
	cases := []struct {
		name     string
		sdr, raw *imaging.Image
	}{
		// All-white SDR is deliberate: fitAnchor drops clipped pixels, so it never touches
		// the RAW here and the out-of-range read happens in the parallel loop.
		{"raw smaller, white sdr", fill(imaging.New(64, 64), 1.0), fill(imaging.New(32, 32), 1.0)},
		{"raw smaller, mid sdr", fill(imaging.New(64, 64), 0.5), fill(imaging.New(32, 32), 0.5)},
		{"raw bigger", fill(imaging.New(32, 32), 0.5), fill(imaging.New(64, 64), 0.5)},
		{"same pixel count, different shape", fill(imaging.New(64, 16), 0.5), fill(imaging.New(16, 64), 0.5)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, mode := range []Mode{ModeHighlight, ModeRawBoost, ModeDevelop} {
				o := DefaultOptions()
				o.Mode = mode
				hdr, _, err := Compute(c.sdr, c.raw, o)
				if !errors.Is(err, ErrDimMismatch) {
					t.Fatalf("mode %d: err = %v, want ErrDimMismatch", mode, err)
				}
				if hdr != nil {
					t.Errorf("mode %d: got an image alongside the error", mode)
				}
			}
			// Build keeps the old signature, so it reports the same input error as a panic —
			// but on the CALLER's goroutine, where recover() can see it.
			var rec any
			func() {
				defer func() { rec = recover() }()
				_, _ = Build(c.sdr, c.raw, DefaultOptions())
			}()
			err, _ := rec.(error)
			if !errors.Is(err, ErrDimMismatch) {
				t.Fatalf("Build panicked with %v (%T), want ErrDimMismatch", rec, rec)
			}
		})
	}
}

// TestNegativeRawSampleCannotPoisonTheGainMap pins the NaN-poisoning bug: one RAW sample below
// -eps made math.Log2 return NaN, and because Go's builtin min/max PROPAGATE NaN, neither
// xmath.Clamp here nor the max-tracking in gainmap could filter it back out. The gain map's
// MaxLog2 went NaN and every encoded byte became uint8(NaN) = 0 — a structurally valid Ultra HDR
// file with no HDR in it. Measured before the fix: MaxLog2 = NaN and 0 of 4096 gain-map bytes
// non-zero, against 1024 of 4096 for the same scene without the poisoned pixel.
func TestNegativeRawSampleCannotPoisonTheGainMap(t *testing.T) {
	// A 64x64 luma ramp with a clipped block on the right, where the RAW keeps real headroom.
	scene := func() (sdr, raw *imaging.Image) {
		const W, H = 64, 64
		sdr, raw = imaging.New(W, H), imaging.New(W, H)
		for y := range H {
			for x := range W {
				i := (y*W + x) * 3
				s, r := float32(x)/float32(W-1), float32(x)/float32(W-1)
				if x >= 48 {
					s, r = 0.98, 3.0
				}
				for c := range 3 {
					sdr.Pix[i+c], raw.Pix[i+c] = s, r
				}
			}
		}
		return sdr, raw
	}
	o := DefaultOptions()
	o.Mode = ModeRawBoost
	o.Strength, o.Threshold, o.ChromaStrength = 1.0, 0.5, 0.3

	measure := func(poison bool) (nonZero int, maxLog2 float64) {
		sdr, raw := scene()
		if poison {
			raw.Pix[(10*64+10)*3] = -1e-3 // a single negative sample
		}
		hdr, _, err := Compute(sdr, raw, o)
		if err != nil {
			t.Fatal(err)
		}
		for i, v := range hdr.Pix {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				t.Fatalf("poison=%v: Build emitted a non-finite pixel at %d: %v", poison, i, v)
			}
		}
		gmo := gainmap.DefaultOptions()
		gmo.MaxBoostStops = o.MaxBoostStops
		gm, meta, err := gainmap.Compute(sdr, hdr, gmo)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range gm.Pix {
			if b != 0 {
				nonZero++
			}
		}
		return nonZero, meta.MaxLog2[0]
	}

	cleanNZ, cleanMax := measure(false)
	if cleanNZ == 0 {
		t.Fatalf("control scene produced an all-zero gain map (%d bytes); the test would prove nothing", cleanNZ)
	}
	poisonNZ, poisonMax := measure(true)
	if math.IsNaN(poisonMax) {
		t.Errorf("one negative RAW sample drove the gain map's MaxLog2 to NaN")
	}
	if poisonNZ == 0 {
		t.Errorf("one negative RAW sample zeroed the whole gain map: %d non-zero bytes, control had %d", poisonNZ, cleanNZ)
	}
	if poisonNZ != cleanNZ || math.Abs(poisonMax-cleanMax) > 1e-9 {
		t.Errorf("the poisoned pixel changed the gain map beyond itself: nonzero %d vs %d, MaxLog2 %v vs %v",
			poisonNZ, cleanNZ, poisonMax, cleanMax)
	}
}

// TestGainLog2RejectsBadSamples covers the guard directly, including the NaN cases xmath.Clamp
// cannot catch (builtin min/max propagate NaN).
func TestGainLog2RejectsBadSamples(t *testing.T) {
	const maxStops = 3.0
	nan := math.NaN()
	cases := []struct {
		name     string
		num, den float64
		want     float64
	}{
		{"negative raw", -1e-3, 0.5, 0},
		{"very negative raw", -100, 0.5, 0},
		{"NaN raw", nan, 0.5, 0},
		{"NaN sdr", 0.5, nan, 0},
		{"negative sdr", 0.5, -1e-3, 0},
		{"both zero", 0, 0, 0},
		{"no gain", 0.5, 0.5, 0},
		{"one stop", 1.0 - logEps, 0.5 - logEps, 1},
		{"clamped at the ceiling", 100, 0.5, maxStops},
		{"+Inf raw", math.Inf(1), 0.5, maxStops},
		{"darker raw floors at zero", 0.1, 0.5, 0},
	}
	for _, c := range cases {
		got := gainLog2(c.num, c.den, maxStops)
		if math.IsNaN(got) {
			t.Errorf("%s: gainLog2 returned NaN", c.name)
			continue
		}
		if math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: gainLog2(%v, %v) = %v, want %v", c.name, c.num, c.den, got, c.want)
		}
	}
}

// rawBoostScene builds a scene with a stable midtone anchor (raw==sdr there, so k≈1) plus one
// clipped highlight where the RAW retains headroom. A uniform image is useless for testing
// ModeRawBoost: every pixel lands in the same tone bin, so the anchor absorbs the whole ratio
// and the measured boost is always zero.
func rawBoostScene() (sdr, raw *imaging.Image, clipped int) {
	const W, H = 8, 6
	sdr, raw = imaging.New(W, H), imaging.New(W, H)
	set := func(im *imaging.Image, x, y int, v float32) {
		i := (y*W + x) * 3
		im.Pix[i], im.Pix[i+1], im.Pix[i+2] = v, v, v
	}
	for y := range H {
		for x := range W {
			set(sdr, x, y, 0.4)
			set(raw, x, y, 0.4)
		}
	}
	set(sdr, 0, 0, 0.95) // clipped in the JPEG
	set(raw, 0, 0, 2.0)  // RAW still has detail here
	return sdr, raw, 0
}

// boostStops reports the realised boost at pixel index p, in stops.
func boostStops(hdr, sdr *imaging.Image, p int) float64 {
	return math.Log2(float64(hdr.Pix[p*3]) / float64(sdr.Pix[p*3]))
}

// TestRawBoostStrengthIsMonotone pins the regression where Strength <= 0 was silently coerced to
// 1.0, making the knob non-monotone at exactly the value documented as "no boost": 0 produced MORE
// boost than 0.5.
func TestRawBoostStrengthIsMonotone(t *testing.T) {
	sdr, raw, clipped := rawBoostScene()
	o := DefaultOptions()
	o.Mode = ModeRawBoost
	o.Threshold = 0.5

	var prev float64 = -1
	for _, s := range []float64{0, 0.1, 0.25, 0.5, 1.0} {
		o.Strength = s
		hdr, _ := Build(sdr, raw, o)
		got := boostStops(hdr, sdr, clipped)
		if got < prev-1e-9 {
			t.Errorf("strength %.2f gave %.4f stops, less than the %.4f at the previous step", s, got, prev)
		}
		if s == 0 && math.Abs(got) > 1e-6 {
			t.Errorf("strength 0 must mean no boost, got %.4f stops", got)
		}
		prev = got
	}
}

// TestRawBoostNegativeStrengthIsZeroNotDefault guards the other half of the same bug: a negative
// value must floor at "no boost", never fall back to the default multiplier.
func TestRawBoostNegativeStrengthIsZeroNotDefault(t *testing.T) {
	sdr, raw, clipped := rawBoostScene()
	o := DefaultOptions()
	o.Mode = ModeRawBoost
	o.Threshold = 0.5
	o.Strength = -1
	hdr, _ := Build(sdr, raw, o)
	if got := boostStops(hdr, sdr, clipped); math.Abs(got) > 1e-6 {
		t.Errorf("negative strength boosted by %.4f stops; want 0", got)
	}
}

// TestZeroRampWidthIsAHardStepNotADefault guards against RampWidth <= 0 being silently replaced by
// 0.35. With a hard step at Threshold, a pixel just below it gets nothing and one just above gets
// everything.
func TestZeroRampWidthIsAHardStepNotADefault(t *testing.T) {
	o := DefaultOptions()
	// 2 stops at the plateau. This used to be written Strength: 2 — that spelling now means
	// "twice HighlightStops", i.e. 3 stops, which is the A9 unit change and not what this test
	// is about.
	o.HighlightStops = 2
	o.Strength = 1
	o.Threshold = 0.5
	o.RampWidth = 0

	below, rb := pair(0.45)
	hdrBelow, _ := Build(below, rb, o)
	if d := hdrBelow.Pix[0] - below.Pix[0]; math.Abs(float64(d)) > 1e-3 {
		t.Errorf("hard step boosted below the threshold: %.4f -> %.4f", below.Pix[0], hdrBelow.Pix[0])
	}
	above, ra := pair(0.55)
	hdrAbove, _ := Build(above, ra, o)
	if got := boostStops(hdrAbove, above, 0); math.Abs(got-2) > 1e-3 {
		t.Errorf("hard step above the threshold gave %.4f stops, want the full 2", got)
	}
	// 0.35 would have ramped rather than stepped, leaving 0.55 well short of full strength.
	o.RampWidth = 0.35
	ramped, _ := Build(above, ra, o)
	if boostStops(ramped, above, 0) >= 2-1e-3 {
		t.Error("RampWidth 0 and 0.35 behave identically; the zero case is being defaulted away")
	}
}

// TestThresholdAtOrAboveWhiteDisablesBoost pins the regression where clamping the ramp top to 1.0
// collapsed the smoothstep into a step, so a threshold of exactly 1.0 delivered FULL boost to pure
// white — the opposite of what raising the dial should do.
func TestThresholdAtOrAboveWhiteDisablesBoost(t *testing.T) {
	white, rawWhite := pair(1.0)
	for _, mode := range []Mode{ModeHighlight, ModeRawBoost} {
		for _, th := range []float64{1.0, 1.5} {
			o := DefaultOptions()
			o.Mode = mode
			o.Strength = 2
			o.Threshold = th
			hdr, _ := Build(white, rawWhite, o)
			if got := boostStops(hdr, white, 0); math.Abs(got) > 1e-6 {
				t.Errorf("mode %d threshold %.1f boosted white by %.4f stops; want 0", mode, th, got)
			}
		}
	}
}

func TestStrengthZeroIsTameInMidtones(t *testing.T) {
	sdr, raw := pair(0.6) // an upper-midtone, below the recovery gate
	o := DefaultOptions()
	o.Strength = 0
	hdr, _ := Build(sdr, raw, o)
	// with strength 0 and raw==sdr, HDR should equal SDR (no boost)
	if d := hdr.Pix[0] - sdr.Pix[0]; d > 1e-3 || d < -1e-3 {
		t.Errorf("strength 0 boosted a midtone: hdr=%.3f sdr=%.3f", hdr.Pix[0], sdr.Pix[0])
	}
}

func TestLowerThresholdBoostsMoreOfTheRange(t *testing.T) {
	o := DefaultOptions()
	o.Strength = 2
	// Probe a low-midtone inside the boost ramp (below RecoverLo): boosted when threshold=0.2
	// but not when threshold=0.9.
	const probe = 0.38
	sdr, raw := pair(probe)
	o.Threshold = 0.9
	hi, _ := Build(sdr, raw, o)
	o.Threshold = 0.2
	lo, _ := Build(sdr, raw, o)
	if !(lo.Pix[0] > hi.Pix[0]+1e-3) {
		t.Errorf("lowering threshold did not increase boost: lo=%.3f hi=%.3f", lo.Pix[0], hi.Pix[0])
	}
	if hi.Pix[0] > probe+1e-3 {
		t.Errorf("high threshold should leave a %.2f midtone unboosted, got %.3f", probe, hi.Pix[0])
	}
}

func TestStrengthIntensifiesBrights(t *testing.T) {
	o := DefaultOptions()
	o.Threshold = 0.3
	sdr, raw := pair(0.85)
	o.Strength = 0.5
	weak, _ := Build(sdr, raw, o)
	o.Strength = 3.0
	strong, _ := Build(sdr, raw, o)
	if !(strong.Pix[0] > weak.Pix[0]+1e-2) {
		t.Errorf("higher strength did not intensify: strong=%.3f weak=%.3f", strong.Pix[0], weak.Pix[0])
	}
}

func TestLogBoostCurveShape(t *testing.T) {
	const maxStops = 3.0
	// Endpoints are fixed for any b.
	for _, b := range []float64{0, 2, 6} {
		if got := logBoostCurve(0, maxStops, b); got != 0 {
			t.Errorf("b=%v: logBoostCurve(0)=%v, want 0", b, got)
		}
		if got := logBoostCurve(maxStops, maxStops, b); math.Abs(got-maxStops) > 1e-9 {
			t.Errorf("b=%v: logBoostCurve(max)=%v, want %v", b, got, maxStops)
		}
	}
	// b=0 is the identity.
	if got := logBoostCurve(1.5, maxStops, 0); got != 1.5 {
		t.Errorf("b=0 not identity: %v", got)
	}
	// b>0 lifts a mid gain, and lifts more as b grows (concave, monotonic in b).
	lin := 1.5
	low := logBoostCurve(1.5, maxStops, 2)
	high := logBoostCurve(1.5, maxStops, 6)
	if !(low > lin && high > low) {
		t.Errorf("expected mid lift increasing with b: lin=%v b2=%v b6=%v", lin, low, high)
	}
}

func TestRawLiftBrightensUnclippedMidHighlights(t *testing.T) {
	// raw == sdr, so there is nothing to recover: any brightening must come from the lift.
	sdr, raw := pair(0.7) // an upper-midtone above the gate
	o := DefaultOptions()
	o.Mode = ModeRawBoost
	o.Strength = 1
	o.Threshold = 0.5

	base, _ := Build(sdr, raw, o) // no lift: unclipped midtone is untouched
	if d := math.Abs(float64(base.Pix[0] - sdr.Pix[0])); d > 1e-3 {
		t.Fatalf("baseline changed an unclipped midtone: %.3f", base.Pix[0])
	}

	o.SynthLift = 1 // ~1 stop at the plateau
	lifted, _ := Build(sdr, raw, o)
	if !(lifted.Pix[0] > base.Pix[0]+1e-2) {
		t.Errorf("raw-lift did not brighten an unclipped midtone: base=%.3f lifted=%.3f", base.Pix[0], lifted.Pix[0])
	}

	// A shadow below the threshold must stay masked (no dark->bright glow).
	sdrS, rawS := pair(0.1)
	shadow, _ := Build(sdrS, rawS, o)
	if shadow.Pix[0] > 0.12 {
		t.Errorf("raw-lift leaked into shadows: %.3f", shadow.Pix[0])
	}
}
