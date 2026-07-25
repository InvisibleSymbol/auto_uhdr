package gainmap

import (
	"math"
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
