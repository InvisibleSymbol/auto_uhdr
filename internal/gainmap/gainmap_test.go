package gainmap

import (
	"errors"
	"math"
	"slices"
	"testing"

	"github.com/invis/arw2uhdr/internal/imaging"
)

// A uniform 2× HDR boost should reconstruct closely at full weight.
func TestRoundTripUniformBoost(t *testing.T) {
	W, H := 16, 16
	sdr := imaging.New(W, H)
	hdr := imaging.New(W, H)
	for i := 0; i < W*H*3; i++ {
		sdr.Pix[i] = 0.4
		hdr.Pix[i] = 0.8 // +1 stop
	}
	o := DefaultOptions()
	o.MaxBoostStops = 3
	gm, meta, err := Compute(sdr, hdr, o)
	if err != nil {
		t.Fatal(err)
	}
	rec := Reconstruct(sdr, gm, meta, 1.0)
	var maxErr float64
	for i := 0; i < W*H*3; i++ {
		d := math.Abs(float64(rec.Pix[i]) - float64(hdr.Pix[i]))
		if d > maxErr {
			maxErr = d
		}
	}
	if maxErr > 0.02 {
		t.Errorf("round-trip maxErr=%.4f (want <0.02)", maxErr)
	}
	// max content boost should be ~1 stop
	if math.Abs(meta.MaxLog2[0]-1.0) > 0.05 {
		t.Errorf("MaxLog2=%.3f, want ~1.0", meta.MaxLog2[0])
	}
}

// Where HDR==SDR the gain must be ~0 (no spurious boost).
func TestNoBoostWhereEqual(t *testing.T) {
	W, H := 8, 8
	sdr := imaging.New(W, H)
	hdr := imaging.New(W, H)
	for i := 0; i < W*H*3; i++ {
		sdr.Pix[i] = 0.3
		hdr.Pix[i] = 0.3
	}
	// add one boosted pixel so range is non-degenerate
	hdr.Pix[0] = 0.6
	gm, meta, err := Compute(sdr, hdr, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	rec := Reconstruct(sdr, gm, meta, 1.0)
	// pixel 1 (equal) should reconstruct ~0.3
	if d := math.Abs(float64(rec.Pix[3]) - 0.3); d > 0.02 {
		t.Errorf("equal pixel reconstructed %.3f, want ~0.3", rec.Pix[3])
	}
}

// Highlight neutralization must remove per-channel colour from the gain inside
// clipped highlights (a blown white region stays neutral) while preserving it for
// unclipped colour (a dark, coloured region keeps its per-channel boost).
func TestHighlightNeutralization(t *testing.T) {
	// px0: reference that maxes every channel (sets a generous maxLog2).
	// px1: clipped near-white with divergent per-channel HDR -> should neutralize.
	// px2: dark neutral SDR with divergent HDR -> below the gate -> should stay coloured.
	sdr := imaging.New(3, 1)
	hdr := imaging.New(3, 1)
	set := func(im *imaging.Image, p int, r, g, b float32) {
		im.Pix[p*3], im.Pix[p*3+1], im.Pix[p*3+2] = r, g, b
	}
	set(sdr, 0, 0.5, 0.5, 0.5)
	set(hdr, 0, 4.0, 4.0, 4.0) // +3 stops, all channels
	set(sdr, 1, 0.98, 0.98, 0.98)
	set(hdr, 1, 0.98*3.5, 0.98*2.5, 0.98*1.3) // strongly coloured recovery
	set(sdr, 2, 0.30, 0.30, 0.30)
	set(hdr, 2, 0.90, 0.60, 0.45) // coloured, but dark (unclipped)

	o := DefaultOptions()
	o.MultiChannel = true
	o.MaxBoostStops = 3

	withNeutral, meta, err := Compute(sdr, hdr, o)
	if err != nil {
		t.Fatal(err)
	}
	rec := Reconstruct(sdr, withNeutral, meta, 1.0)
	ratio := func(p int) float64 { return float64(rec.Pix[p*3]) / float64(rec.Pix[p*3+2]) } // R/B
	if r := ratio(1); r > 1.08 {
		t.Errorf("clipped highlight not neutralized: R/B=%.3f (want ~1)", r)
	}
	if r := ratio(2); r < 1.4 {
		t.Errorf("dark coloured region lost its colour: R/B=%.3f (want >1.4)", r)
	}

	// With neutralization off, the clipped highlight stays coloured.
	o.NeutralizeHighlights = false
	off, meta2, err := Compute(sdr, hdr, o)
	if err != nil {
		t.Fatal(err)
	}
	rec2 := Reconstruct(sdr, off, meta2, 1.0)
	if r := float64(rec2.Pix[3]) / float64(rec2.Pix[5]); r < 1.8 {
		t.Errorf("without neutralization the highlight should stay coloured, R/B=%.3f", r)
	}
}

// A per-channel (RGB) gain map must reconstruct distinct per-channel boosts.
func TestMultiChannelRoundTrip(t *testing.T) {
	const W, H = 12, 12
	sdr := imaging.New(W, H)
	hdr := imaging.New(W, H)
	// SDR mid-gray; HDR pushes R +1 stop, G +0.5, B +2 stops.
	boosts := [3]float64{2.0, math.Sqrt2, 4.0}
	for p := range W * H {
		i := p * 3
		for c := range 3 {
			sdr.Pix[i+c] = 0.25
			hdr.Pix[i+c] = float32(0.25 * boosts[c])
		}
	}
	o := DefaultOptions()
	o.MultiChannel = true
	o.MaxBoostStops = 3 // caps blue's +2 comfortably
	gm, meta, err := Compute(sdr, hdr, o)
	if err != nil {
		t.Fatal(err)
	}
	if gm.Channels != 3 || !meta.MultiChannel {
		t.Fatalf("expected 3-channel map, got %d", gm.Channels)
	}
	rec := Reconstruct(sdr, gm, meta, 1.0)
	for c := range 3 {
		want := float32(0.25 * boosts[c])
		if d := math.Abs(float64(rec.Pix[c] - want)); d > 0.02 {
			t.Errorf("channel %d reconstructed %.3f, want %.3f", c, rec.Pix[c], want)
		}
	}
}

// ---------------------------------------------------------------------------
// Mid-range accuracy.
//
// TestRoundTripUniformBoost and TestMultiChannelRoundTrip both feed a *uniform*
// boost, so every channel's own maximum is its own gain: the encoder emits 255
// everywhere (measured: a byte histogram of exactly map[255:256] and map[255:432])
// and the tests only ever check the saturated endpoint. The tests below sweep a
// gain ramp so the encoding has to be accurate across the whole 0..255 code range.
// ---------------------------------------------------------------------------

// midRampScene builds a W*H ramp whose per-channel log2 gain sweeps 0..chMax[c] with a
// deliberately off-grid exponent, so the gains do not land on exact code boundaries.
func midRampScene(w, h int, o Options, chMax [3]float64) (sdr, hdr *imaging.Image, gains func(p, c int) float64) {
	n := w * h
	sdr, hdr = imaging.New(w, h), imaging.New(w, h)
	gains = func(p, c int) float64 {
		return chMax[c] * math.Pow(float64(p)/float64(n-1), 1.3)
	}
	for p := range n {
		s := 0.03 + 0.55*float64(p)/float64(n-1)
		for c := range 3 {
			sdr.Pix[p*3+c] = float32(s)
			hdr.Pix[p*3+c] = float32((s+o.OffsetSDR)*math.Exp2(gains(p, c)) - o.OffsetHDR)
		}
	}
	return sdr, hdr, gains
}

// checkRoundTrip asserts the reconstruction is within half a quantizer step of the
// requested gain. With Gamma 1 the encoder's only error source is the 8-bit quantization
// of logRecovery, so the honest bound is (MaxLog2/255)/2 stops per channel — 0.0059 stops
// at MaxLog2 = 3, i.e. 0.41% in value. Anything worse is a real encoding defect, not noise.
func checkRoundTrip(t *testing.T, sdr, hdr, rec *imaging.Image, meta Metadata, gains func(p, c int) float64, nCh int) {
	t.Helper()
	const relTol = 0.005 // 0.5%: half an LSB at MaxLog2 = 3 is 0.406%
	var worstStops, worstRel float64
	for p := range sdr.W * sdr.H {
		for c := range 3 {
			i := p*3 + c
			ci := c
			if nCh == 1 {
				ci = 0
			}
			stopTol := meta.MaxLog2[ci]/255/2 + 1e-6
			got := math.Log2((float64(rec.Pix[i]) + meta.OffsetHDR[ci]) / (float64(sdr.Pix[i]) + meta.OffsetSDR[ci]))
			dStops := math.Abs(got - gains(p, c))
			rel := math.Abs(float64(rec.Pix[i])-float64(hdr.Pix[i])) / (float64(hdr.Pix[i]) + meta.OffsetHDR[ci])
			worstStops, worstRel = math.Max(worstStops, dStops), math.Max(worstRel, rel)
			if dStops > stopTol {
				t.Fatalf("pixel %d ch %d: reconstructed %.5f stops, want %.5f (err %.6f > half-LSB %.6f)",
					p, c, got, gains(p, c), dStops, stopTol)
			}
			if rel > relTol {
				t.Fatalf("pixel %d ch %d: reconstructed %.5f, want %.5f (rel err %.5f > %.5f)",
					p, c, rec.Pix[i], hdr.Pix[i], rel, relTol)
			}
		}
	}
	t.Logf("worst round-trip error: %.6f stops, %.5f relative", worstStops, worstRel)
}

// assertMidRange fails unless the map actually exercises the interior of the code range,
// so the test cannot silently degenerate into the saturated-endpoint check it replaces.
func assertMidRange(t *testing.T, gm *GainMap, wantDistinct int) {
	t.Helper()
	seen := map[uint8]bool{}
	mid := 0
	for _, b := range gm.Pix {
		seen[b] = true
		if b > 0 && b < 255 {
			mid++
		}
	}
	if len(seen) < wantDistinct {
		t.Fatalf("gain map uses only %d distinct byte values, want >= %d (test is not exercising mid-range)", len(seen), wantDistinct)
	}
	if frac := float64(mid) / float64(len(gm.Pix)); frac < 0.9 {
		t.Fatalf("only %.1f%% of gain-map bytes are strictly inside (0,255), want >= 90%%", 100*frac)
	}
}

// A luminance gain map must be accurate across the whole code range, not just at 255.
func TestRoundTripMidRangeSingleChannel(t *testing.T) {
	o := DefaultOptions()
	o.MaxBoostStops = 0 // derive from data: nothing is truncated, so error == quantization
	sdr, hdr, gains := midRampScene(37, 7, o, [3]float64{3, 3, 3})
	gm, meta, err := Compute(sdr, hdr, o)
	if err != nil {
		t.Fatal(err)
	}
	assertMidRange(t, gm, 200)
	checkRoundTrip(t, sdr, hdr, Reconstruct(sdr, gm, meta, 1.0), meta, gains, 1)
}

// The same sweep per channel, with three different per-channel ceilings, must survive the
// RGB (MultiChannel) path — each channel gets its own MaxLog2 and its own code range.
func TestRoundTripMidRangeMultiChannel(t *testing.T) {
	o := DefaultOptions()
	o.MultiChannel = true
	o.NeutralizeHighlights = false // measure the per-channel encoding itself
	o.MaxBoostStops = 0
	chMax := [3]float64{3.0, 2.0, 1.0}
	sdr, hdr, gains := midRampScene(37, 7, o, chMax)
	gm, meta, err := Compute(sdr, hdr, o)
	if err != nil {
		t.Fatal(err)
	}
	if gm.Channels != 3 || !meta.MultiChannel {
		t.Fatalf("expected a 3-channel map, got %d channels (MultiChannel=%v)", gm.Channels, meta.MultiChannel)
	}
	for c := range 3 {
		if d := math.Abs(meta.MaxLog2[c] - chMax[c]); d > 1e-3 {
			t.Fatalf("channel %d MaxLog2=%.5f, want %.5f", c, meta.MaxLog2[c], chMax[c])
		}
	}
	assertMidRange(t, gm, 200)
	checkRoundTrip(t, sdr, hdr, Reconstruct(sdr, gm, meta, 1.0), meta, gains, 3)
}

// ---------------------------------------------------------------------------
// Non-finite input (finding: one negative RAW pixel zeroed the entire gain map).
// ---------------------------------------------------------------------------

// A single non-finite sample must not escape its own pixel. Before the fix, one NaN
// survived `localMax[c] = max(localMax[c], g[c])` (builtin max propagates NaN), made
// MaxLog2 NaN, and turned every encoded byte into uint8(NaN) = 0: measured 0 of 4096
// bytes nonzero and `hdrgm:GainMapMax="NaN"` in the emitted XMP.
func TestNonFiniteSampleDoesNotZeroTheMap(t *testing.T) {
	const W, H = 64, 64
	build := func() (sdr, hdr *imaging.Image) {
		sdr, hdr = imaging.New(W, H), imaging.New(W, H)
		for p := range W * H {
			v := float32(p%255+1) / 255 * 0.8
			for c := range 3 {
				sdr.Pix[p*3+c] = v
				hdr.Pix[p*3+c] = v * 2 // a uniform +1 stop everywhere
			}
		}
		return sdr, hdr
	}
	clean, cleanHDR := build()
	_, cleanMeta, err := Compute(clean, cleanHDR, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}

	poisons := []struct {
		name string
		val  float32
	}{
		{"NaN", float32(math.NaN())},
		{"+Inf", float32(math.Inf(1))},
		{"-Inf", float32(math.Inf(-1))},
	}
	for _, poison := range poisons {
		name, bad := poison.name, poison.val
		for _, side := range []string{"hdr", "sdr"} {
			for _, multi := range []bool{false, true} {
				o := DefaultOptions()
				o.MultiChannel = multi
				sdr, hdr := build()
				if side == "hdr" {
					hdr.Pix[100*3+1] = bad
				} else {
					sdr.Pix[100*3+1] = bad
				}
				gm, meta, err := Compute(sdr, hdr, o)
				if err != nil {
					t.Fatalf("%s in %s (multi=%v): Compute failed: %v", name, side, multi, err)
				}
				for c := range 3 {
					fields := []struct {
						label string
						v     float64
					}{
						{"MaxLog2", meta.MaxLog2[c]}, {"MinLog2", meta.MinLog2[c]}, {"Gamma", meta.Gamma[c]},
						{"OffsetSDR", meta.OffsetSDR[c]}, {"OffsetHDR", meta.OffsetHDR[c]},
					}
					for _, f := range fields {
						if math.IsNaN(f.v) || math.IsInf(f.v, 0) {
							t.Fatalf("%s in %s (multi=%v): meta.%s[%d] = %v; a non-finite sample "+
								"escaped into the metadata and would be written to XMP verbatim", name, side, multi, f.label, c, f.v)
						}
					}
				}
				if math.IsNaN(meta.CapacityMax) || math.IsInf(meta.CapacityMax, 0) {
					t.Fatalf("%s in %s (multi=%v): meta.CapacityMax = %v", name, side, multi, meta.CapacityMax)
				}
				nz := 0
				for _, b := range gm.Pix {
					if b != 0 {
						nz++
					}
				}
				if frac := float64(nz) / float64(len(gm.Pix)); frac < 0.95 {
					t.Fatalf("%s in %s (multi=%v): only %d of %d gain-map bytes are nonzero (%.1f%%); "+
						"one bad sample flattened the whole map", name, side, multi, nz, len(gm.Pix), 100*frac)
				}
				if d := math.Abs(meta.MaxLog2[0] - cleanMeta.MaxLog2[0]); d > 0.02 {
					t.Fatalf("%s in %s (multi=%v): MaxLog2=%.5f, clean run gives %.5f (drift %.5f)",
						name, side, multi, meta.MaxLog2[0], cleanMeta.MaxLog2[0], d)
				}
			}
		}
	}
}

// Non-finite Options must not be able to produce an all-zero map or NaN metadata either:
// a NaN Gamma alone made math.Pow return NaN for every sample.
func TestNonFiniteOptionsAreNormalized(t *testing.T) {
	const W, H = 8, 8
	sdr, hdr := imaging.New(W, H), imaging.New(W, H)
	for i := range W * H * 3 {
		sdr.Pix[i] = 0.4
		hdr.Pix[i] = 0.8
	}
	nan, inf := math.NaN(), math.Inf(1)
	cases := []struct {
		name   string
		mutate func(*Options)
	}{
		{"Gamma=NaN", func(o *Options) { o.Gamma = nan }},
		{"Gamma=+Inf", func(o *Options) { o.Gamma = inf }},
		{"Gamma=0", func(o *Options) { o.Gamma = 0 }},
		{"OffsetSDR=NaN", func(o *Options) { o.OffsetSDR = nan }},
		{"OffsetHDR=NaN", func(o *Options) { o.OffsetHDR = nan }},
		{"MaxBoostStops=NaN", func(o *Options) { o.MaxBoostStops = nan }},
		{"SmoothFrac=NaN", func(o *Options) { o.SmoothFrac = nan }},
		{"NeutralizeLo=NaN", func(o *Options) { o.MultiChannel = true; o.NeutralizeLo = nan }},
	}
	for _, tc := range cases {
		name := tc.name
		o := DefaultOptions()
		tc.mutate(&o)
		gm, meta, err := Compute(sdr, hdr, o)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for c := range 3 {
			if v := meta.MaxLog2[c]; math.IsNaN(v) || math.IsInf(v, 0) {
				t.Fatalf("%s: meta.MaxLog2[%d] = %v", name, c, v)
			}
			if v := meta.Gamma[c]; math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
				t.Fatalf("%s: meta.Gamma[%d] = %v", name, c, v)
			}
			if v := meta.OffsetSDR[c]; math.IsNaN(v) || math.IsInf(v, 0) {
				t.Fatalf("%s: meta.OffsetSDR[%d] = %v", name, c, v)
			}
			if v := meta.OffsetHDR[c]; math.IsNaN(v) || math.IsInf(v, 0) {
				t.Fatalf("%s: meta.OffsetHDR[%d] = %v", name, c, v)
			}
		}
		nz := 0
		for _, b := range gm.Pix {
			if b != 0 {
				nz++
			}
		}
		if nz == 0 {
			t.Fatalf("%s: every gain-map byte is 0; a +1-stop boost was encoded as no boost at all", name)
		}
	}
}

// Reconstruct is handed metadata parsed from foreign files, so it must not turn a bad
// XMP value into a whole image of NaN pixels — and, where the bad field has a sane
// fallback, it must still apply the boost the gain map actually encodes rather than
// silently collapsing to black or to no boost at all.
func TestReconstructSurvivesNonFiniteMetadata(t *testing.T) {
	const W, H = 4, 4
	const sdrVal = 0.4
	sdr := imaging.New(W, H)
	for i := range W * H * 3 {
		sdr.Pix[i] = sdrVal
	}
	gm := &GainMap{W: W, H: H, Channels: 1, Pix: make([]uint8, W*H), ScaleFactor: 1}
	for i := range gm.Pix {
		gm.Pix[i] = 128 // mid code: ~half of MaxLog2
	}
	nan := math.NaN()
	cases := []struct {
		name string
		meta Metadata
		// wantBoost: MaxLog2 survives sanitization, so byte 128 must still lift the pixel.
		wantBoost bool
	}{
		{"MaxLog2 NaN", Metadata{MaxLog2: [3]float64{nan, nan, nan}, Gamma: [3]float64{1, 1, 1}}, false},
		{"MinLog2 NaN", Metadata{MinLog2: [3]float64{nan, nan, nan}, MaxLog2: [3]float64{2, 2, 2}, Gamma: [3]float64{1, 1, 1}}, true},
		{"Gamma 0", Metadata{MaxLog2: [3]float64{2, 2, 2}}, true},
		{"Gamma NaN", Metadata{MaxLog2: [3]float64{2, 2, 2}, Gamma: [3]float64{nan, nan, nan}}, true},
		{"Gamma +Inf", Metadata{MaxLog2: [3]float64{2, 2, 2}, Gamma: [3]float64{math.Inf(1), math.Inf(1), math.Inf(1)}}, true},
		{"OffsetSDR NaN", Metadata{MaxLog2: [3]float64{2, 2, 2}, Gamma: [3]float64{1, 1, 1}, OffsetSDR: [3]float64{nan, nan, nan}}, true},
		{"OffsetHDR NaN", Metadata{MaxLog2: [3]float64{2, 2, 2}, Gamma: [3]float64{1, 1, 1}, OffsetHDR: [3]float64{nan, nan, nan}}, true},
	}
	for _, tc := range cases {
		name := tc.name
		rec := Reconstruct(sdr, gm, tc.meta, 1.0)
		for i, v := range rec.Pix {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				t.Fatalf("%s: reconstructed pixel %d = %v", name, i, v)
			}
		}
		// byte 128 with MaxLog2 2 is ~1.004 stops: ~0.818 from an SDR of 0.4.
		if tc.wantBoost && rec.Pix[0] < 0.5 {
			t.Fatalf("%s: reconstructed %.4f from an SDR of %.2f; the bad field has a sane fallback, "+
				"so the ~1-stop boost the gain map encodes must survive it (want > 0.5)", name, rec.Pix[0], sdrVal)
		}
	}
	// A non-finite sample in the SDR image itself must be contained: the poisoned samples
	// go to 0, every other sample keeps its boost. The metadata here is entirely finite,
	// so only the per-sample guard can catch this.
	good := Metadata{MaxLog2: [3]float64{2, 2, 2}, Gamma: [3]float64{1, 1, 1},
		OffsetSDR: [3]float64{1.0 / 64, 1.0 / 64, 1.0 / 64},
		OffsetHDR: [3]float64{1.0 / 64, 1.0 / 64, 1.0 / 64}}
	badSDR := sdr.Clone()
	badSDR.Pix[5] = float32(nan)
	badSDR.Pix[8] = float32(math.Inf(1))
	bad := Reconstruct(badSDR, gm, good, 1.0)
	for i, v := range bad.Pix {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			t.Fatalf("non-finite SDR sample: reconstructed sample %d = %v; a poisoned input sample "+
				"must be folded to 0, not written through to the output", i, v)
		}
	}
	for i, v := range bad.Pix {
		if i == 5 || i == 8 {
			continue
		}
		if v < 0.5 {
			t.Fatalf("non-finite SDR sample: clean sample %d = %.4f; poisoning samples 5 and 8 must "+
				"not cost the other samples their boost (want > 0.5)", i, v)
		}
	}

	// a non-finite weight must not poison the output either
	rec := Reconstruct(sdr, gm, Metadata{MaxLog2: [3]float64{2, 2, 2}, Gamma: [3]float64{1, 1, 1}}, nan)
	for i, v := range rec.Pix {
		if math.IsNaN(float64(v)) {
			t.Fatalf("weight=NaN: reconstructed pixel %d = %v", i, v)
		}
	}
}

// ---------------------------------------------------------------------------
// Downsampled round-trip alignment.
// ---------------------------------------------------------------------------

// Reconstruct must invert Compute's binning exactly. Compute bins with y/sf; Reconstruct
// used to upsample with y*gm.H/H, which disagrees on every coordinate past the first short
// bin whenever the dimension is not a multiple of sf. Measured at H=10, sf=3 (gm.H=4):
// rows 5 and 8 read the wrong bin, and row 5 came back as 2.12 stops instead of 1.23.
func TestReconstructInvertsComputeBinning(t *testing.T) {
	o := DefaultOptions()
	o.ScaleFactor = 3
	o.MaxBoostStops = 0

	// build a 1-D ramp along the given axis: coordinate v gets exactly v*0.3 stops.
	ramp := func(w, h int) (sdr, hdr *imaging.Image) {
		sdr, hdr = imaging.New(w, h), imaging.New(w, h)
		for p := range w * h {
			for c := range 3 {
				sdr.Pix[p*3+c] = 0.25
				hdr.Pix[p*3+c] = float32((0.25+o.OffsetSDR)*math.Exp2(float64(p)*0.3) - o.OffsetHDR)
			}
		}
		return sdr, hdr
	}
	for _, axis := range []string{"rows", "cols"} {
		w, h := 1, 10
		if axis == "cols" {
			w, h = 10, 1
		}
		sdr, hdr := ramp(w, h)
		gm, meta, err := Compute(sdr, hdr, o)
		if err != nil {
			t.Fatal(err)
		}
		if gm.ScaleFactor != o.ScaleFactor {
			t.Fatalf("%s: gm.ScaleFactor=%d, want %d", axis, gm.ScaleFactor, o.ScaleFactor)
		}
		// Decode each gain-map cell directly: this is the value Reconstruct must reproduce
		// for every source coordinate that Compute folded into that cell.
		cell := func(gv int) float64 {
			enc := float64(gm.Pix[gv]) / 255
			return meta.MinLog2[0]*(1-enc) + meta.MaxLog2[0]*enc
		}
		rec := Reconstruct(sdr, gm, meta, 1.0)
		for v := range w * h {
			i := v * 3
			want := cell(v / o.ScaleFactor)
			got := math.Log2((float64(rec.Pix[i]) + meta.OffsetHDR[0]) / (float64(sdr.Pix[i]) + meta.OffsetSDR[0]))
			if math.Abs(got-want) > 1e-4 {
				t.Errorf("%s: coordinate %d reconstructed %.4f stops but Compute binned it into cell %d = %.4f stops "+
					"(Reconstruct read cell %d); the upsample mapping disagrees with the binning",
					axis, v, got, v/o.ScaleFactor, want, v*len(gm.Pix)/(w*h))
			}
		}
	}
}

// Every (dimension, scale factor) pair must round-trip its binning, not just H=10/sf=3.
func TestUpsampleMappingMatchesBinningExhaustively(t *testing.T) {
	for full := 1; full <= 64; full++ {
		for sf := 1; sf <= 16; sf++ {
			gmDim := (full + sf - 1) / sf
			idx := binIndex(full, gmDim, sf)
			for v := range full {
				if idx[v] != v/sf {
					t.Fatalf("full=%d sf=%d gmDim=%d: binIndex[%d]=%d, Compute bins it into %d",
						full, sf, gmDim, v, idx[v], v/sf)
				}
			}
		}
	}
	// An unknown ScaleFactor (a map that did not come from Compute) must still stay in range.
	for _, sf := range []int{0, -1, 7} {
		idx := binIndex(10, 3, sf)
		for v, gv := range idx {
			if gv < 0 || gv > 2 {
				t.Fatalf("sf=%d: binIndex(10,3)[%d]=%d out of range", sf, v, gv)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// MaxBoostStops semantics.
// ---------------------------------------------------------------------------

// MaxBoostStops caps the SDR->HDR *ratio*, not the absolute HDR value. This pins that,
// because internal/hdrbuild's softShoulder reads the same number as an absolute ceiling
// (2^maxStops) and the two only agree where SDR == 1.
func TestMaxBoostStopsCapsTheRatioNotTheAbsoluteValue(t *testing.T) {
	o := DefaultOptions()
	o.MaxBoostStops = 3 // an absolute reading of this would be "HDR may reach 8.0"
	sdr, hdr := imaging.New(4, 1), imaging.New(4, 1)
	for p := range 4 {
		for c := range 3 {
			sdr.Pix[p*3+c] = 0.25
			hdr.Pix[p*3+c] = 4.0 // 2^2: half the absolute ceiling, but 3.92 stops of ratio
		}
	}
	required := math.Log2((4.0 + o.OffsetHDR) / (0.25 + o.OffsetSDR))
	if required <= o.MaxBoostStops {
		t.Fatalf("test scene is not above the cap: required %.4f stops", required)
	}
	gm, meta, err := Compute(sdr, hdr, o)
	if err != nil {
		t.Fatal(err)
	}
	if meta.MaxLog2[0] != o.MaxBoostStops {
		t.Fatalf("MaxLog2=%.5f, want the cap %.1f", meta.MaxLog2[0], o.MaxBoostStops)
	}
	if gm.Pix[0] != 255 {
		t.Fatalf("a sample above the cap must saturate; got byte %d", gm.Pix[0])
	}
	rec := Reconstruct(sdr, gm, meta, 1.0)
	wantCapped := (0.25+o.OffsetSDR)*math.Exp2(o.MaxBoostStops) - o.OffsetHDR
	if d := math.Abs(float64(rec.Pix[0]) - wantCapped); d > 1e-3 {
		t.Fatalf("reconstructed %.5f, want the ratio-capped %.5f (an absolute cap would keep 4.0)",
			rec.Pix[0], wantCapped)
	}
	// The shortfall is the whole point: measured 47.3% for this scene.
	shortfall := 100 * (1 - float64(rec.Pix[0])/4.0)
	if shortfall < 40 {
		t.Fatalf("expected a large truncation shortfall, got %.1f%%", shortfall)
	}
	t.Logf("SDR 0.25, HDR 4.0 (2^2, under the 2^3 absolute ceiling): required %.4f stops of ratio, "+
		"cap %.1f, reconstructed %.4f — %.1f%% short", required, o.MaxBoostStops, rec.Pix[0], shortfall)
}

// absoluteCeiling replicates internal/hdrbuild's softShoulder: a smooth compressive
// shoulder that asymptotes to 2^maxStops in the ABSOLUTE value domain. It is copied here
// (rather than imported) so this test pins the semantic difference itself and does not
// break when hdrbuild's shoulder is retuned.
func absoluteCeiling(v, maxStops float64) float64 {
	if v <= 0 {
		return 0
	}
	lv := math.Log2(v)
	knee := maxStops - 0.7
	if lv <= knee {
		return v
	}
	span := maxStops - knee
	return math.Exp2(knee + span*math.Tanh((lv-knee)/span))
}

// A producer that caps the ABSOLUTE HDR value at 2^MaxBoostStops (hdrbuild's soft shoulder)
// still hands Compute samples whose RATIO exceeds the same number, and the encoder has to
// truncate them. That used to be invisible; ComputeWithStats now measures it.
//
// Measured on this scene (SDR ramp 0.05..1.0, a uniform 4.5-stop request, absolute ceiling
// at 2^3): 251 of 256 samples truncated, worst sample 62.6% dimmer than the HDR image asked
// for, peak required ratio 4.41 stops against a 3.0 cap.
//
// On real ARW+JPEG pairs (7 samples, shipped defaults, camera JPEG as base) the same effect
// is small but grows with strength: nothing truncated at --strength 1.0 or 1.5; 0.0002% and
// 0.0005% of samples on two scenes at --strength 2.0 (worst sample 9.1% and 13.1% dim); and
// 0.28% of samples at --strength 3.0 (worst sample 53.6% dim).
func TestStatsReportRatioCapTruncation(t *testing.T) {
	const N = 256
	const maxStops = 3.0
	const wantStops = 4.5
	sdr, hdr := imaging.New(N, 1), imaging.New(N, 1)
	for p := range N {
		s := 0.05 + 0.95*float64(p)/float64(N-1)
		h := absoluteCeiling(s*math.Exp2(wantStops), maxStops) // producer caps the VALUE
		for c := range 3 {
			sdr.Pix[p*3+c] = float32(s)
			hdr.Pix[p*3+c] = float32(h)
		}
	}

	o := DefaultOptions()
	o.MaxBoostStops = maxStops // encoder caps the RATIO
	gm, meta, st, err := ComputeWithStats(sdr, hdr, o)
	if err != nil {
		t.Fatal(err)
	}
	if st.Samples != N || st.Channels != 1 || st.Bytes != len(gm.Pix) {
		t.Fatalf("Stats shape: Samples=%d Channels=%d Bytes=%d, want %d/1/%d", st.Samples, st.Channels, st.Bytes, N, len(gm.Pix))
	}
	if st.Truncated[0] != 251 {
		t.Errorf("Truncated=%d samples, want the measured 251 (an absolute-value ceiling of 2^%.0f "+
			"leaves this many samples asking for more than %.1f stops of ratio)", st.Truncated[0], maxStops, maxStops)
	}
	if d := math.Abs(st.TruncatedFrac() - 251.0/256.0); d > 1e-9 {
		t.Errorf("TruncatedFrac=%.6f, want %.6f", st.TruncatedFrac(), 251.0/256.0)
	}
	if d := math.Abs(st.MaxRequiredLog2[0] - 4.4115); d > 5e-4 {
		t.Errorf("MaxRequiredLog2=%.4f, want the measured 4.4115 stops", st.MaxRequiredLog2[0])
	}
	if st.MaxRequiredLog2[0] <= meta.MaxLog2[0] {
		t.Errorf("MaxRequiredLog2=%.4f must exceed the encoded MaxLog2=%.4f on a truncating scene",
			st.MaxRequiredLog2[0], meta.MaxLog2[0])
	}
	if st.Saturated != 252 {
		t.Errorf("Saturated=%d bytes, want the measured 252", st.Saturated)
	}
	if d := math.Abs(st.SaturatedFrac() - 252.0/256.0); d > 1e-9 {
		t.Errorf("SaturatedFrac=%.6f, want %.6f", st.SaturatedFrac(), 252.0/256.0)
	}

	// The statistic must describe a real loss: the reconstruction is dimmer than the HDR.
	rec := Reconstruct(sdr, gm, meta, 1.0)
	var worst float64
	for p := range N {
		worst = math.Max(worst, 1-float64(rec.Pix[p*3])/float64(hdr.Pix[p*3]))
	}
	if d := math.Abs(100*worst - 62.59); d > 0.1 {
		t.Errorf("worst sample is %.2f%% dimmer than requested, want the measured 62.59%%", 100*worst)
	}

	// Same scene, cap derived from the data: nothing is truncated and nothing is lost.
	o.MaxBoostStops = 0
	gm2, meta2, st2, err := ComputeWithStats(sdr, hdr, o)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Truncated != [3]int{} || st2.TruncatedFrac() != 0 {
		t.Errorf("MaxBoostStops=0 must never truncate, got %v", st2.Truncated)
	}
	rec2 := Reconstruct(sdr, gm2, meta2, 1.0)
	worst = 0
	for p := range N {
		worst = math.Max(worst, math.Abs(1-float64(rec2.Pix[p*3])/float64(hdr.Pix[p*3])))
	}
	if worst > 0.01 {
		t.Errorf("uncapped round-trip is %.2f%% off; only quantization should remain", 100*worst)
	}

	// The count is per channel on the RGB path.
	o.MaxBoostStops = maxStops
	o.MultiChannel = true
	o.NeutralizeHighlights = false
	_, _, st3, err := ComputeWithStats(sdr, hdr, o)
	if err != nil {
		t.Fatal(err)
	}
	if st3.Channels != 3 || st3.Truncated != [3]int{251, 251, 251} {
		t.Errorf("RGB path: Channels=%d Truncated=%v, want 3 and [251 251 251]", st3.Channels, st3.Truncated)
	}
	if d := math.Abs(st3.TruncatedFrac() - 251.0/256.0); d > 1e-9 {
		t.Errorf("RGB TruncatedFrac=%.6f, want %.6f", st3.TruncatedFrac(), 251.0/256.0)
	}
}

// Compute is ComputeWithStats without the statistics; the two must not diverge.
func TestComputeMatchesComputeWithStats(t *testing.T) {
	sdr, hdr, _ := midRampScene(21, 5, DefaultOptions(), [3]float64{3, 2, 1})
	for _, multi := range []bool{false, true} {
		o := DefaultOptions()
		o.MultiChannel = multi
		a, ma, err := Compute(sdr, hdr, o)
		if err != nil {
			t.Fatal(err)
		}
		b, mb, st, err := ComputeWithStats(sdr, hdr, o)
		if err != nil {
			t.Fatal(err)
		}
		if ma != mb {
			t.Fatalf("multi=%v: metadata differs: %+v vs %+v", multi, ma, mb)
		}
		if !slices.Equal(a.Pix, b.Pix) || a.W != b.W || a.H != b.H || a.Channels != b.Channels {
			t.Fatalf("multi=%v: gain maps differ", multi)
		}
		if st.Bytes != len(b.Pix) || st.Samples != sdr.W*sdr.H {
			t.Fatalf("multi=%v: Stats=%+v does not describe the map it came with", multi, st)
		}
	}
	// A dimension mismatch still reports the error, with zero stats.
	_, _, st, err := ComputeWithStats(imaging.New(4, 4), imaging.New(4, 5), DefaultOptions())
	if !errors.Is(err, ErrDimMismatch) {
		t.Fatalf("dimension mismatch: err=%v, want ErrDimMismatch", err)
	}
	if st != (Stats{}) {
		t.Fatalf("dimension mismatch: Stats=%+v, want zero", st)
	}
}
