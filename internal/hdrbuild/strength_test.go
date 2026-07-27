package hdrbuild

import (
	"math"
	"testing"

	"github.com/invis/arw2uhdr/internal/imaging"
)

// allModes is every mode Compute dispatches on. Several assertions below are about
// Strength and MaxBoostStops meaning the same thing regardless of which one is selected,
// so they have to run over all of them rather than over the default.
var allModes = []Mode{ModeHighlight, ModeRawBoost, ModeDevelop}

func modeName(m Mode) string {
	switch m {
	case ModeRawBoost:
		return "ModeRawBoost"
	case ModeDevelop:
		return "ModeDevelop"
	default:
		return "ModeHighlight"
	}
}

// appliedStops returns the boost each sample actually received, in stops.
func appliedStops(hdr, sdr *imaging.Image, i int) float64 {
	s, h := float64(sdr.Pix[i]), float64(hdr.Pix[i])
	if s <= 0 || h <= 0 {
		return 0
	}
	return math.Log2(h / s)
}

// TestStrengthZeroIsTheSDRInEveryMode is the A9 finding as an assertion, and it fails on the
// behaviour that shipped before it: Strength used to be stops of display boost in
// ModeHighlight and a multiplier in ModeRawBoost, so Strength 0 turned off the display lift
// but left the recovery splice running unconditionally. Measured on the seven Sony samples at
// Strength 0: ModeRawBoost gave 0.000 stops everywhere while ModeHighlight still gave up to
// 0.571 — the same dial, at the same documented "no boost" setting, doing two different things.
//
// The bar here is exact equality, not a tolerance. "No boost" is a multiplication by 2^0, and
// the shoulder is the identity below its knee, so every sample must come back untouched.
func TestStrengthZeroIsTheSDRInEveryMode(t *testing.T) {
	sdr, raw := goldenScene(true)
	for _, m := range allModes {
		o := DefaultOptions()
		o.Mode = m
		o.Strength = 0
		hdr, _, err := Compute(sdr, raw, o)
		if err != nil {
			t.Fatalf("%s: %v", modeName(m), err)
		}
		worst, at := 0.0, -1
		for i := range sdr.Pix {
			if d := math.Abs(float64(hdr.Pix[i] - sdr.Pix[i])); d > worst {
				worst, at = d, i
			}
		}
		if worst != 0 {
			t.Errorf("%s at Strength 0 moved sample %d by %.6g (%.4f stops): 0 must mean the SDR untouched",
				modeName(m), at, worst, appliedStops(hdr, sdr, at))
		}
	}
}

// TestStrengthIsTheSameMultiplierInEveryMode: with Strength a dimensionless multiplier on the
// total log2 boost, doubling it must double the stops each sample receives, in every mode. If
// any mode scaled only part of its boost — which is exactly what ModeHighlight used to do,
// scaling the display lift but not the recovery — the ratio would come out below 2.
func TestStrengthIsTheSameMultiplierInEveryMode(t *testing.T) {
	sdr, raw := goldenScene(true)
	for _, m := range allModes {
		o := DefaultOptions()
		o.Mode = m
		o.MaxBoostStops = 10 // keep the ceiling and the shoulder out of the measurement
		o.Strength = 1
		one, _, err := Compute(sdr, raw, o)
		if err != nil {
			t.Fatalf("%s: %v", modeName(m), err)
		}
		o.Strength = 2
		two, _, err := Compute(sdr, raw, o)
		if err != nil {
			t.Fatalf("%s: %v", modeName(m), err)
		}
		worst, checked := 0.0, 0
		for i := range sdr.Pix {
			e1 := appliedStops(one, sdr, i)
			if e1 < 0.05 { // nothing to scale
				continue
			}
			checked++
			worst = math.Max(worst, math.Abs(appliedStops(two, sdr, i)-2*e1))
		}
		if checked == 0 {
			t.Fatalf("%s: no sample received a measurable boost, so the scaling is untested", modeName(m))
		}
		if worst > 1e-3 {
			t.Errorf("%s: Strength 2 is off from twice Strength 1 by %.5f stops over %d samples",
				modeName(m), worst, checked)
		}
	}
}

// TestHighlightStopsCarriesTheMagnitude: the stop-valued half of the old Strength moved to its
// own field, so a plateau pixel with no recovery to do receives exactly HighlightStops stops at
// Strength 1 — and exactly twice that at Strength 2, which is the unit change A9 introduced.
// The scene is a flat 0.7 midtone with raw == sdr: above the boost ramp's top (0.65), below the
// recovery gate's bottom (0.90), so the display lift is the only term in play.
func TestHighlightStopsCarriesTheMagnitude(t *testing.T) {
	sdr, raw := pair(0.7)
	for _, c := range []struct {
		strength, stops, want float64
	}{
		{1, 1.5, 1.5},
		{1, 0.5, 0.5},
		{1, 3.0, 3.0},
		{2, 1.5, 3.0}, // the A9 unit change: "--strength 2" is now 2 x HighlightStops
	} {
		o := DefaultOptions()
		o.MaxBoostStops = 6 // above every want, so neither the ceiling nor the shoulder binds
		o.Strength, o.HighlightStops = c.strength, c.stops
		hdr, _, err := Compute(sdr, raw, o)
		if err != nil {
			t.Fatal(err)
		}
		got := appliedStops(hdr, sdr, 0)
		if math.Abs(got-c.want) > 1e-4 {
			t.Errorf("Strength %.1f, HighlightStops %.1f gave %.4f stops, want %.4f",
				c.strength, c.stops, got, c.want)
		}
	}
}

// TestMaxBoostStopsLimitsTheTotalBoost is the R3/P2 fix. The ceiling used to clamp only the
// RAW-derived component in ModeRawBoost and nothing at all in the other two modes, so
// SynthLift and HighlightStops could each carry the result past the stated maximum. Both knobs
// are driven past the ceiling here on purpose; under the old code ModeRawBoost reached
// clamp(rg) + SynthLift and ModeHighlight was never clamped at all.
func TestMaxBoostStopsLimitsTheTotalBoost(t *testing.T) {
	sdr, raw := goldenScene(true)
	for _, m := range allModes {
		for _, ceiling := range []float64{0.25, 0.5, 1.0} {
			o := DefaultOptions()
			o.Mode = m
			o.MaxBoostStops = ceiling
			o.HighlightStops = 4.0 // ModeHighlight: far past the ceiling
			o.SynthLift = 2.0      // ModeRawBoost: added after the old clamp
			_, st, err := ComputeWithStats(sdr, raw, o)
			if err != nil {
				t.Fatalf("%s: %v", modeName(m), err)
			}
			if st.MaxBoost > ceiling+1e-9 {
				t.Errorf("%s: MaxBoostStops %.2f but %.4f stops were applied", modeName(m), ceiling, st.MaxBoost)
			}
			if st.ClampedFrac <= 0 {
				t.Errorf("%s: MaxBoostStops %.2f clamped nothing, so the limit is untested here",
					modeName(m), ceiling)
			}
		}
	}
}

// TestStatsExposeAnInertCeiling is the other half of the R3/P2 answer: rather than widening the
// gate to make MaxBoostStops move, the ceiling is scoped to a live constraint and Stats say
// when it is not one. Measured at the shipped settings on the seven Sony samples the boost tops
// out at 0.22-1.61 stops, so every ceiling from there to the 3.0 default is byte-identical —
// that is a property of the scene, and MaxBoost/ClampedFrac report it instead of hiding it.
func TestStatsExposeAnInertCeiling(t *testing.T) {
	sdr, raw := goldenScene(true)
	o := DefaultOptions()
	o.Mode = ModeRawBoost
	o.MaxBoostStops = 4
	hdr, a, err := ComputeWithStats(sdr, raw, o)
	if err != nil {
		t.Fatal(err)
	}
	if a.ClampedFrac != 0 {
		t.Fatalf("the 4-stop ceiling clamped %.4f of this scene, so it is not the inert case", a.ClampedFrac)
	}
	if a.MaxBoost >= o.MaxBoostStops {
		t.Fatalf("MaxBoost %.4f reaches the ceiling %.2f: nothing to report as inert", a.MaxBoost, o.MaxBoostStops)
	}
	o.MaxBoostStops = 8
	_, b, err := ComputeWithStats(sdr, raw, o)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(a.MaxBoost-b.MaxBoost) > 1e-9 {
		t.Errorf("raising an already-inert ceiling from 4 to 8 changed the applied boost: %.6f -> %.6f",
			a.MaxBoost, b.MaxBoost)
	}

	// MaxBoost must be the boost the pixels actually got, not a number kept alongside them.
	// With a 4-stop ceiling the shoulder's knee sits at 2^3.3, well above this scene, so the
	// two are directly comparable.
	measured := 0.0
	for i := range sdr.Pix {
		measured = math.Max(measured, appliedStops(hdr, sdr, i))
	}
	t.Logf("MaxBoost %.6f stops, ClampedFrac %.6f, measured from the pixels %.6f",
		a.MaxBoost, a.ClampedFrac, measured)
	if math.Abs(measured-a.MaxBoost) > 1e-6 {
		t.Errorf("Stats.MaxBoost is %.6f but the pixels show %.6f", a.MaxBoost, measured)
	}
}

// TestComputeMatchesComputeWithStats: Compute is documented as the same build without the
// statistics, and the anchor it returns is the fitted one at the reference tone.
func TestComputeMatchesComputeWithStats(t *testing.T) {
	sdr, raw := goldenScene(true)
	o := DefaultOptions()
	plain, k, err := Compute(sdr, raw, o)
	if err != nil {
		t.Fatal(err)
	}
	withStats, st, err := ComputeWithStats(sdr, raw, o)
	if err != nil {
		t.Fatal(err)
	}
	if k != st.Anchor {
		t.Errorf("Compute returned anchor %v, ComputeWithStats %v", k, st.Anchor)
	}
	for i := range plain.Pix {
		if plain.Pix[i] != withStats.Pix[i] {
			t.Fatalf("sample %d differs: %v vs %v", i, plain.Pix[i], withStats.Pix[i])
		}
	}
}
