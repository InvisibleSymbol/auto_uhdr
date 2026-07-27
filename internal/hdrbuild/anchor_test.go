package hdrbuild

import (
	"math"
	"testing"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/imaging"
)

// toneScene builds a w×h frame whose columns sweep linear luma uniformly along the anchor's
// sqrt tone axis, so every tone bin receives the same number of samples. at(t) supplies the
// SDR and RAW triples at tone t; every row is identical, which makes the fit deterministic
// and the expected values computable in closed form.
func toneScene(w, h int, at func(t float64) (sdr, raw [3]float64)) (*imaging.Image, *imaging.Image) {
	s, r := imaging.New(w, h), imaging.New(w, h)
	for x := range w {
		u := float64(x) / float64(w-1)
		sv, rv := at(u * u)
		for y := range h {
			i := (y*w + x) * 3
			for c := range 3 {
				s.Pix[i+c] = float32(sv[c])
				r.Pix[i+c] = float32(rv[c])
			}
		}
	}
	return s, r
}

// trueRatio is the sdr/raw the synthetic scenes below are built to have at tone t. It sweeps
// 0.8 at black to 4.0 at white — a 2.3-stop swing, which is the size measured on DSC01220 —
// and it differs per channel, which is the part a single scalar cannot represent at all: the
// per-channel disagreement is what renders as a colour cast rather than a brightness error.
func trueRatio(t float64) [3]float64 {
	base := 0.8 + 3.2*t
	return [3]float64{base, base * (1 + 0.20*t), base * (1 - 0.15*t)}
}

// ratioScene is trueRatio realised as a gray SDR ramp (so SDR luma == t exactly, whatever the
// luma weights are) over a RAW that carries the same tone divided by the ratio.
func ratioScene(w, h int) (*imaging.Image, *imaging.Image) {
	return toneScene(w, h, func(t float64) (s, r [3]float64) {
		k := trueRatio(t)
		for c := range 3 {
			s[c], r[c] = t, t/k[c]
		}
		return s, r
	})
}

// scalarAnchor is the pre-R4 anchor: one per-channel median of sdr/raw over a fixed luma
// window. It is here so the tone-dependent fit is measured against the thing it replaced
// rather than against an absolute number pulled out of the air.
func scalarAnchor(sdr, raw *imaging.Image, o Options) [3]float64 {
	w := o.lumaWeights()
	var acc [3][]float64
	for p := range sdr.W * sdr.H {
		i := p * 3
		y := w[0]*float64(sdr.Pix[i]) + w[1]*float64(sdr.Pix[i+1]) + w[2]*float64(sdr.Pix[i+2])
		if y < anchorGlobalLo || y > anchorGlobalHi {
			continue
		}
		for c := range 3 {
			sv, rv := float64(sdr.Pix[i+c]), float64(raw.Pix[i+c])
			if sv <= anchorEps || rv <= anchorEps {
				continue
			}
			acc[c] = append(acc[c], sv/rv)
		}
	}
	var k [3]float64
	for c := range 3 {
		if len(acc[c]) == 0 {
			k[c] = 1
			continue
		}
		k[c] = median(acc[c])
	}
	return k
}

// TestToneAnchorBeatsAScalarOnAToneDependentRatio is the R4 finding as an assertion. The
// anchor converts RAW magnitudes into JPEG-relative gains, so its residual lands directly on
// the boost; when sdr/raw genuinely varies with tone, a scalar has to split the difference and
// its error grows toward the highlights, by a different amount per channel.
//
// Measured on the seven Sony samples, pixel-weighted mean |residual| over unclipped pixels
// fell from 0.30-1.56 stops (scalar) to 0.02-0.09 (this fit), and DSC01885's top-bin channel
// spread from 0.563 stops to 0.063.
func TestToneAnchorBeatsAScalarOnAToneDependentRatio(t *testing.T) {
	sdr, raw := ratioScene(256, 64)
	o := DefaultOptions()
	a := fitAnchor(sdr, raw, o)
	k := scalarAnchor(sdr, raw, o)

	var fitWorst, scalarWorst float64
	for _, l := range []float64{0.05, 0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8, 0.9} {
		want := trueRatio(l)
		got := a.at(l)
		for c := range 3 {
			fitWorst = math.Max(fitWorst, math.Abs(math.Log2(got[c]/want[c])))
			scalarWorst = math.Max(scalarWorst, math.Abs(math.Log2(k[c]/want[c])))
		}
	}
	t.Logf("worst |log2(predicted/actual)|: tone fit %.4f st, scalar %.4f st", fitWorst, scalarWorst)
	if fitWorst > 0.10 {
		t.Errorf("tone anchor is off by %.4f stops somewhere in 0.05..0.90 luma, want <= 0.10", fitWorst)
	}
	if scalarWorst < 0.8 {
		t.Fatalf("scalar anchor is only off by %.4f stops on this scene: it does not have a "+
			"tone-dependent ratio to fail at, so the comparison proves nothing", scalarWorst)
	}
	if fitWorst*5 > scalarWorst {
		t.Errorf("tone anchor %.4f st vs scalar %.4f st: less than the 5x improvement the fit exists for",
			fitWorst, scalarWorst)
	}
}

// TestAnchorRefusesClippedSDR: where a JPEG channel sits at its clip point, sdr/raw measures
// the clip and not the tone curve, and it does so worst in the bins that carry the entire
// recovery. Those pixels must not reach the fit at all.
func TestAnchorRefusesClippedSDR(t *testing.T) {
	// Above tone 0.80 the SDR is pinned at white while the RAW collapses, so the measured
	// ratio there is ~25 (+4.6 stops past the truth). Only the clip filter stops it.
	sdr, raw := toneScene(256, 64, func(t float64) (s, r [3]float64) {
		k := trueRatio(t)
		for c := range 3 {
			if t >= 0.80 {
				s[c], r[c] = 1.0, 0.04
				continue
			}
			s[c], r[c] = t, t/k[c]
		}
		return s, r
	})
	a := fitAnchor(sdr, raw, DefaultOptions())
	got := a.at(1.0)
	t.Logf("anchor at white: %.4f %.4f %.4f (poisoned ratio was 25)", got[0], got[1], got[2])
	for c := range 3 {
		if got[c] > 6 {
			t.Errorf("channel %d anchor at white is %.4f: the clipped block reached the fit", c, got[c])
		}
		// The top surviving bin sits at tone ~0.80, so flat extrapolation should hold roughly
		// trueRatio(0.80) rather than collapsing to unity.
		if want := trueRatio(0.80)[c]; math.Abs(math.Log2(got[c]/want)) > 0.35 {
			t.Errorf("channel %d anchor at white is %.4f, want ~%.4f (the last unclipped tone)", c, got[c], want)
		}
	}

	// Flat extrapolation: above the top populated bin the anchor holds its last fitted value,
	// so every tone up there resolves to the same triple. Continuing the fitted slope instead
	// would compound the sparsest bin's noise into the region that carries the whole boost.
	if a.at(0.97) != a.at(1.0) {
		t.Errorf("extrapolation above the top populated bin is not flat: at(0.97)=%v at(1.0)=%v",
			a.at(0.97), a.at(1.0))
	}
}

// TestAnchorRefusesRawAboveLinearLimit: above raw.Meta.LinearLimit, LibRaw's blend_highlights
// has rebuilt clipped channels out of the unclipped ones, so the value is a chroma
// reconstruction sitting +0.31..+0.77 stops above true linear on the Sony samples — not a
// linear ratio at all. The control half of this test sets the limit back to 1.0 and shows the
// fit does get poisoned without it, which is what makes the first half a test of the filter.
func TestAnchorRefusesRawAboveLinearLimit(t *testing.T) {
	const poisonFrom, limit = 0.60, 0.30
	sdr, raw := toneScene(256, 64, func(t float64) (s, r [3]float64) {
		k := trueRatio(t)
		for c := range 3 {
			s[c] = t
			r[c] = t / k[c]
			if t >= poisonFrom {
				r[c] = 0.9 // above the limit, and implying a ratio near 1 instead of ~3
			}
		}
		return s, r
	})

	o := DefaultOptions()
	o.RawLinearLimit = limit
	filtered := fitAnchor(sdr, raw, o).at(1.0)

	o.RawLinearLimit = 1.0 // "the RAW is linear all the way up", i.e. no filter
	unfiltered := fitAnchor(sdr, raw, o).at(1.0)

	t.Logf("anchor at white: limit %.2f -> %.4f, limit 1.00 -> %.4f (truth at the last clean tone %.4f)",
		limit, filtered[0], unfiltered[0], trueRatio(poisonFrom)[0])
	for c := range 3 {
		if want := trueRatio(poisonFrom)[c]; filtered[c] < 0.8*want {
			t.Errorf("channel %d: with the limit at %.2f the anchor at white is %.4f, want >= %.4f — "+
				"the super-linear RAW got into the fit", c, limit, filtered[c], 0.8*want)
		}
		if unfiltered[c] > 1.5 {
			t.Fatalf("channel %d: even with no limit the anchor at white is %.4f, so the poisoned "+
				"block never mattered and the filter is not what this test measured", c, unfiltered[c])
		}
	}
}

// TestAnchorFallsBackToTheScalarWhenNoBinQualifies: if no tone bin holds enough samples there
// is no curve to fit, and inventing one out of noise is worse than the behaviour this
// replaced. The documented fallback is the old scalar median over the old luma window, so
// assert exactly that — a frame too small for any bin to reach the minimum count.
func TestAnchorFallsBackToTheScalarWhenNoBinQualifies(t *testing.T) {
	W, H := 3, 3 // 9 samples, below the floor of 16 per bin
	sdr, raw := imaging.New(W, H), imaging.New(W, H)
	for p := range W * H {
		i := p * 3
		sdr.Pix[i], sdr.Pix[i+1], sdr.Pix[i+2] = 0.5, 0.5, 0.6
		raw.Pix[i], raw.Pix[i+1], raw.Pix[i+2] = 0.25, 0.20, 0.15
	}
	a := fitAnchor(sdr, raw, DefaultOptions())
	got, want := a.at(0.2), [3]float64{2.0, 2.5, 4.0}
	for c := range 3 {
		if math.Abs(got[c]-want[c]) > 1e-3 {
			t.Errorf("fallback anchor channel %d = %.4f, want the scalar median %.4f", c, got[c], want[c])
		}
	}
	// A fallback is flat by construction: same value at every tone.
	if a.at(0.05) != a.at(0.95) {
		t.Errorf("fallback anchor is not flat: %v vs %v", a.at(0.05), a.at(0.95))
	}
}

// TestLumaWeightsFollowOptionsSpace is the S4 plumbing: the luminance behind the gate, the
// anchor's tone axis and the neutral RAW gain is a property of the primaries, not a constant.
// The zero value must keep reproducing today's BT.709 behaviour, since no caller sets it yet.
func TestLumaWeightsFollowOptionsSpace(t *testing.T) {
	if got, want := (Options{}).lumaWeights(), color.WorkingSpace.LumaWeights(); got != want {
		t.Errorf("unset Space resolves to %v, want the working space's %v", got, want)
	}
	// color.Unknown's own weights are all zero, which would make every luminance 0; the
	// resolver has to catch that rather than pass it through.
	if (Options{Space: color.Unknown}).lumaWeights() == (color.Unknown).LumaWeights() {
		t.Error("Space Unknown passed its all-zero weights straight through")
	}
	if got, want := (Options{Space: color.DisplayP3}).lumaWeights(), color.DisplayP3.LumaWeights(); got != want {
		t.Errorf("Space DisplayP3 resolves to %v, want %v", got, want)
	}
	if (Options{Space: color.DisplayP3}).lumaWeights() == (Options{Space: color.SRGB}).lumaWeights() {
		t.Fatal("P3 and BT.709 luma weights are identical, so this test cannot see the space at all")
	}
}

// TestSpaceChangesTheRendition: the weights have to reach the pixels, not just the resolver.
// A saturated-green ramp is the sensitive scene — green is where BT.709 (0.7152) and P3
// (0.6917) disagree most, and in ModeHighlight the SDR luma drives the boost ramp directly —
// and the assertion is two-sided: the unset default must be bit-identical to the explicit
// working space, and P3 must actually move the output.
func TestSpaceChangesTheRendition(t *testing.T) {
	W, H := 64, 64
	sdr, raw := imaging.New(W, H), imaging.New(W, H)
	for p := range W * H {
		i := p * 3
		g := 0.30 + 0.65*float32(p%W)/float32(W-1)
		sdr.Pix[i], sdr.Pix[i+1], sdr.Pix[i+2] = 0.10, g, 0.05
		raw.Pix[i], raw.Pix[i+1], raw.Pix[i+2] = 0.05, g*0.55, 0.02
	}
	base := DefaultOptions()

	unset, _, err := Compute(sdr, raw, base)
	if err != nil {
		t.Fatal(err)
	}
	explicit := base
	explicit.Space = color.WorkingSpace
	same, _, err := Compute(sdr, raw, explicit)
	if err != nil {
		t.Fatal(err)
	}
	for i := range unset.Pix {
		if unset.Pix[i] != same.Pix[i] {
			t.Fatalf("sample %d: unset Space gives %v, explicit working space gives %v — the "+
				"default no longer reproduces today's behaviour", i, unset.Pix[i], same.Pix[i])
		}
	}

	p3 := base
	p3.Space = color.DisplayP3
	other, _, err := Compute(sdr, raw, p3)
	if err != nil {
		t.Fatal(err)
	}
	var worst float64
	for i := range unset.Pix {
		worst = math.Max(worst, math.Abs(float64(unset.Pix[i]-other.Pix[i])))
	}
	t.Logf("largest sample difference between BT.709 and P3 luma weights: %.6g", worst)
	if worst < 5e-3 {
		t.Errorf("a P3 Space moves the rendition by only %.3g: the weights are not reaching the "+
			"pixels in any load-bearing way", worst)
	}
}
