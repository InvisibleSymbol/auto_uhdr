package gainmap

import (
	"math"
	"testing"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/imaging"
)

// uniform builds a flat 8x8 frame of one RGB triple, so the whole gain map reduces to a
// single value that can be computed in closed form from the luma weights.
func uniform(v [3]float64) *imaging.Image {
	const w, h = 8, 8
	im := imaging.New(w, h)
	for p := range w * h {
		for c := range 3 {
			im.Pix[p*3+c] = float32(v[c])
		}
	}
	return im
}

// TestSpaceResolvesToWorkingSpaceByDefault: Options.Space is a new field, so every existing
// caller leaves it at its zero value — and that zero value is color.Unknown, whose own luma
// weights are all zero. Passing those through would make every luminance exactly 0 and the
// single-channel map a constant. The resolver has to catch it.
func TestSpaceResolvesToWorkingSpaceByDefault(t *testing.T) {
	if got, want := (Options{}).lumaWeights(), color.WorkingSpace.LumaWeights(); got != want {
		t.Errorf("unset Space resolves to %v, want the working space's %v", got, want)
	}
	if got, want := DefaultOptions().lumaWeights(), color.WorkingSpace.LumaWeights(); got != want {
		t.Errorf("DefaultOptions resolves to %v, want %v", got, want)
	}
	if (Options{}).lumaWeights() == (color.Unknown).LumaWeights() {
		t.Error("Space Unknown passed its all-zero weights straight through")
	}
	if got, want := (Options{Space: color.DisplayP3}).lumaWeights(), color.DisplayP3.LumaWeights(); got != want {
		t.Errorf("Space DisplayP3 resolves to %v, want %v", got, want)
	}
}

// TestSingleChannelGainUsesTheSpaceWeights pins the single-channel (luminance) encode to the
// weights of the space the pixels are in, in closed form. The scene boosts only red, so the
// luminance gain is a direct function of the red weight — 0.2126 in BT.709 against 0.2290 in
// P3 — and using the wrong row of the RGB->XYZ matrix is a real error in the encoded map, not
// a rounding difference.
func TestSingleChannelGainUsesTheSpaceWeights(t *testing.T) {
	sdrV := [3]float64{0.25, 0.50, 0.10}
	hdrV := [3]float64{0.75, 0.50, 0.10} // red only
	sdr, hdr := uniform(sdrV), uniform(hdrV)

	spaces := []color.Space{color.LinearSRGB, color.DisplayP3, color.BT2020}
	seen := make([]float64, 0, len(spaces))
	for _, s := range spaces {
		o := DefaultOptions()
		o.MultiChannel = false
		o.MaxBoostStops = 0 // derive the cap from the data, so MaxLog2 is the measured gain
		o.Space = s

		_, meta, err := Compute(sdr, hdr, o)
		if err != nil {
			t.Fatal(err)
		}
		w := s.LumaWeights()
		ls := w[0]*sdrV[0] + w[1]*sdrV[1] + w[2]*sdrV[2]
		lh := w[0]*hdrV[0] + w[1]*hdrV[1] + w[2]*hdrV[2]
		want := math.Log2((lh + o.OffsetHDR) / (ls + o.OffsetSDR))
		if math.Abs(meta.MaxLog2[0]-want) > 1e-9 {
			t.Errorf("%s: MaxLog2 %.9f, want %.9f from that space's weights", s, meta.MaxLog2[0], want)
		}
		seen = append(seen, meta.MaxLog2[0])
		t.Logf("%-12s luma gain %.6f stops", s, meta.MaxLog2[0])
	}
	for i := 1; i < len(seen); i++ {
		if math.Abs(seen[i]-seen[0]) < 1e-3 {
			t.Errorf("space %d encodes the same gain as the first (%.6f vs %.6f): the weights are "+
				"not reaching the encoder", i, seen[i], seen[0])
		}
	}
}

// TestNeutralizeHighlightsUsesTheSpaceWeights: the highlight-neutralization gate is a
// luminance threshold and its blend target is a luminance gain, so it carries the same weights
// as the single-channel path and has to move with the space too.
func TestNeutralizeHighlightsUsesTheSpaceWeights(t *testing.T) {
	// Green-dominant, sitting inside the 0.90..0.97 gate under BT.709 but below it under P3,
	// which weights green lower — so the two spaces neutralize by different amounts.
	sdrV := [3]float64{0.80, 0.98, 0.80}
	hdrV := [3]float64{1.60, 0.98, 0.80}
	sdr, hdr := uniform(sdrV), uniform(hdrV)

	run := func(s color.Space) [3]float64 {
		o := DefaultOptions()
		o.MultiChannel = true
		o.NeutralizeHighlights = true
		o.MaxBoostStops = 0
		o.Space = s
		_, meta, err := Compute(sdr, hdr, o)
		if err != nil {
			t.Fatal(err)
		}
		return meta.MaxLog2
	}
	a, b := run(color.LinearSRGB), run(color.DisplayP3)
	t.Logf("neutralized gains: BT.709 %v, P3 %v", a, b)
	if a == b {
		t.Error("the neutralization gate ignores the colour space")
	}
}

// TestDefaultSpaceReproducesTheHardcodedWeights guards the compatibility claim. The constants
// this replaced were the published four-decimal BT.709 triple (0.2126/0.7152/0.0722); the
// derived weights are the same numbers to 4 decimals but not beyond
// (0.2126390/0.7151687/0.0721923), so the encode is NOT bit-identical everywhere.
//
// Measured on the seven Sony samples at ScaleFactor 2: the shipped configuration
// (MultiChannel, no neutralization) never calls this code at all and is byte-identical;
// neutralized RGB was byte-identical over all 104,799,744 encoded bytes; single-channel
// differed in 6 bytes out of 34,933,248 (0.00002%), each by one code value. Metadata moved by
// at most 2.3e-07 stops. That is the size of the change, and this test pins it: a
// quarter-code-value error bound at any input, which one 8-bit code can straddle but nothing
// larger can.
func TestDefaultSpaceReproducesTheHardcodedWeights(t *testing.T) {
	const oldR, oldG, oldB = 0.2126, 0.7152, 0.0722
	w := (Options{}).lumaWeights()
	if math.Abs(w[0]-oldR) > 5e-5 || math.Abs(w[1]-oldG) > 5e-5 || math.Abs(w[2]-oldB) > 5e-5 {
		t.Fatalf("default weights %v are not the BT.709 triple this replaced", w)
	}
	// Worst-case luminance error over the unit cube: the sum of the per-channel weight
	// deltas, since every channel is in [0,1] and the deltas are independent.
	err := math.Abs(w[0]-oldR) + math.Abs(w[1]-oldG) + math.Abs(w[2]-oldB)
	if err > 1.0/1020.0 { // a quarter of an 8-bit code value
		t.Errorf("worst-case luminance shift %.3g exceeds a quarter code value", err)
	}
	t.Logf("worst-case luminance shift from the old constants: %.3g (%.4f 8-bit codes)", err, err*255)
}
