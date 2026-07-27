package gainmap

import (
	"math"
	"slices"
	"testing"

	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/xmath"
)

// RenderWeight is the weight a conforming Ultra HDR / hdrgm renderer applies to the gain
// map on a display with headroomStops = log2(maxDisplayBoost) of headroom. It is the
// quantity [Metadata.CapacityMax] exists to divide, which is why encoding a
// strength-scaled maximum into it makes the strength dial cancel itself.
func renderWeight(m Metadata, headroomStops float64) float64 {
	if m.CapacityMax <= m.CapacityMin {
		return 1
	}
	return xmath.Clamp01((headroomStops - m.CapacityMin) / (m.CapacityMax - m.CapacityMin))
}

// strengthOpts are the options the strength tests encode with: the shipped defaults minus
// the SDR/HDR offsets and minus the ratio cap. Both are switched off deliberately. The
// 1/64 offsets compress the log-domain gain non-linearly (log2((v*2^g+off)/(v+off)) < g),
// so maxObs/s drifts a few percent with s and would blur an exact proportionality check
// with an artifact that has nothing to do with the capacity bug; the cap would truncate
// the ramp at strength 4 for the same irrelevant reason. Zeroing them makes the observed
// gain exactly s*g0, so the numbers below are the mechanism and nothing else.
func strengthOpts() Options {
	o := DefaultOptions()
	o.OffsetSDR, o.OffsetHDR = 0, 0
	o.MaxBoostStops = 0 // data-derived cap: nothing is truncated
	return o
}

// strengthScene returns an SDR image and the HDR image an upstream renderer running at
// boost multiplier s would produce from it: a single row of n samples whose per-pixel log2
// gain is s*g0, with g0 spanning 0..1.5 stops. Multiplying the log-domain gain is what
// hdrbuild's ModeRawBoost Strength does, so this is the input Compute actually sees at
// --strength s.
//
// strengthSamples is the ramp length: enough steps that the peak sample lands close to the
// analytic maximum, few enough that a Compute call is instant.
const strengthSamples = 64

func strengthScene(s float64) (sdr, hdr *imaging.Image) {
	const n = strengthSamples
	sdr, hdr = imaging.New(n, 1), imaging.New(n, 1)
	const base = 0.25
	for p := range n {
		g0 := 1.5 * float64(p) / float64(n-1)
		for c := range 3 {
			sdr.Pix[p*3+c] = base
			hdr.Pix[p*3+c] = float32(base * math.Exp2(s*g0))
		}
	}
	return sdr, hdr
}

// peakRenderedStops is the boost actually delivered at the brightest sample, in stops,
// after a renderer with the given display headroom has weighted the map.
func peakRenderedStops(sdr *imaging.Image, gm *GainMap, m Metadata, headroomStops float64) float64 {
	rec := Reconstruct(sdr, gm, m, renderWeight(m, headroomStops))
	i := (sdr.W*sdr.H - 1) * 3
	return math.Log2(float64(rec.Pix[i]) / float64(sdr.Pix[i]))
}

// The central regression for the --strength dial: with Options.AppliedStrength set to the
// multiplier the renderer already applied, rendered output must grow with strength at
// EVERY display headroom.
//
// This fails on the old behaviour (CapacityMax = max(MaxLog2), i.e. derived from the
// already-scaled gains). There w = log2(D)/(s*maxObs) and the stored gain is s*g0, so
// below saturation rendered = log2(D)*g0/maxObs — completely independent of s. At
// headroom 0.5 and 1.0 stops the old code is flat across the whole strength range; at 3.0
// stops it saturates and goes flat above s=2. Either flat span trips the check below.
func TestAppliedStrengthScalesRenderedOutput(t *testing.T) {
	strengths := []float64{0.5, 1.0, 2.0, 4.0}
	for _, headroom := range []float64{0.5, 1.0, 2.0, 3.0} {
		var prev, prevS float64
		for i, s := range strengths {
			o := strengthOpts()
			o.AppliedStrength = s
			sdr, hdr := strengthScene(s)
			gm, meta, err := Compute(sdr, hdr, o)
			if err != nil {
				t.Fatal(err)
			}
			got := peakRenderedStops(sdr, gm, meta, headroom)
			if i > 0 && got <= prev+1e-6 {
				t.Errorf("headroom %.1f stops: rendered boost %.4f at strength %.1f did not exceed "+
					"%.4f at strength %.1f — the strength dial is cancelling against CapacityMax",
					headroom, got, s, prev, prevS)
			}
			// The declared capacity is what absorbs the strength, so it must stay put at
			// the ramp's strength-1.0 maximum of 1.5 stops however hard we push. The
			// tolerance covers float32 pixel storage only (~1e-7 in the log2 domain).
			if d := math.Abs(meta.CapacityMax - 1.5); d > 1e-6 {
				t.Errorf("strength %.1f: CapacityMax=%.6f, want 1.5 (the strength-1.0 content max)",
					s, meta.CapacityMax)
			}
			prev, prevS = got, s
		}
	}
}

// Strength must scale the rendered result *proportionally*, not merely monotonically:
// below saturation rendered == min(log2(D)/maxObs1, 1) * s * g0.
func TestAppliedStrengthIsProportionalBelowSaturation(t *testing.T) {
	const headroom = 0.5 // well below the ~1.5-stop capacity, so no clamping
	ref := 0.0
	for _, s := range []float64{0.5, 1.0, 2.0, 4.0} {
		o := strengthOpts()
		o.AppliedStrength = s
		sdr, hdr := strengthScene(s)
		gm, meta, err := Compute(sdr, hdr, o)
		if err != nil {
			t.Fatal(err)
		}
		got := peakRenderedStops(sdr, gm, meta, headroom) / s
		if ref == 0 {
			ref = got
			continue
		}
		if d := math.Abs(got-ref) / ref; d > 1e-6 {
			t.Errorf("strength %.1f: rendered/s = %.4f, want ~%.4f (%.1f%% off) — output is not "+
				"proportional to strength", s, got, ref, d*100)
		}
	}
}

// At strength 1.0 — and for every value meaning "no normalisation" — the encoder must be
// bit-for-bit what it was before AppliedStrength existed: CapacityMax == max(MaxLog2).
func TestAppliedStrengthNeutralValues(t *testing.T) {
	sdr, hdr := strengthScene(1.0)
	baseOpts := DefaultOptions()
	baseOpts.AppliedStrength = 1
	wantGM, wantMeta, err := Compute(sdr, hdr, baseOpts)
	if err != nil {
		t.Fatal(err)
	}
	if d := math.Abs(wantMeta.CapacityMax - max(wantMeta.MaxLog2[0], wantMeta.MaxLog2[1], wantMeta.MaxLog2[2])); d > 1e-12 {
		t.Fatalf("strength 1.0: CapacityMax=%v != max(MaxLog2)=%v", wantMeta.CapacityMax, wantMeta.MaxLog2)
	}
	// 0 is the zero value a caller that never heard of this field will pass; the rest are
	// out of domain and must be coerced rather than propagated into a division.
	for _, s := range []float64{0, 1, -3, math.NaN(), math.Inf(1), math.Inf(-1)} {
		o := DefaultOptions()
		o.AppliedStrength = s
		gm, meta, err := Compute(sdr, hdr, o)
		if err != nil {
			t.Fatalf("AppliedStrength=%v: %v", s, err)
		}
		if meta != wantMeta {
			t.Errorf("AppliedStrength=%v: metadata %+v differs from the strength-1.0 result %+v",
				s, meta, wantMeta)
		}
		if !slices.Equal(gm.Pix, wantGM.Pix) {
			t.Errorf("AppliedStrength=%v: gain map bytes differ from the strength-1.0 result", s)
		}
	}
}

// AppliedStrength must move ONLY the declared capacity. hdrgm:GainMapMax (MaxLog2) is the
// content maximum a decoder inverts the encoding with; normalising it too would corrupt
// the reconstruction rather than fix the dial.
func TestAppliedStrengthLeavesContentMaxAlone(t *testing.T) {
	const s = 4.0
	sdr, hdr := strengthScene(s)
	o := strengthOpts()
	plain, unscaled, err := Compute(sdr, hdr, o) // AppliedStrength defaults to 1
	if err != nil {
		t.Fatal(err)
	}
	o.AppliedStrength = s
	scaled, meta, err := Compute(sdr, hdr, o)
	if err != nil {
		t.Fatal(err)
	}
	if meta.MaxLog2 != unscaled.MaxLog2 {
		t.Errorf("MaxLog2 changed with AppliedStrength: %v vs %v", meta.MaxLog2, unscaled.MaxLog2)
	}
	if !slices.Equal(scaled.Pix, plain.Pix) {
		t.Error("gain map bytes changed with AppliedStrength: only the declared capacity may move")
	}
	if d := math.Abs(meta.CapacityMax - unscaled.CapacityMax/s); d > 1e-12 {
		t.Errorf("CapacityMax=%v, want %v (= unscaled %v / %v)",
			meta.CapacityMax, unscaled.CapacityMax/s, unscaled.CapacityMax, s)
	}
	// Full reconstruction (weight 1) is unchanged: this is a declaration, not a re-encode.
	a := Reconstruct(sdr, plain, unscaled, 1)
	b := Reconstruct(sdr, scaled, meta, 1)
	if !slices.Equal(a.Pix, b.Pix) {
		t.Error("full-weight reconstruction changed with AppliedStrength")
	}
}
