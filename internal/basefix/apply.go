package basefix

import (
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/xmath"
)

// ErrDimMismatch reports that the SDR and RAW images are not the same size. They must be:
// this package reads them at the same pixel index, so a mismatch is not something to
// resize around, it is the caller having skipped registration.
var ErrDimMismatch = errors.New("basefix: sdr and raw dimensions differ")

// Result is what [Apply] produces. Both JPEG and SDRLinear must be carried forward
// together — see the package doc; using the new base with the old linear image is the one
// way to get this silently wrong.
type Result struct {
	// JPEG is the new base image, with the source's metadata segments re-attached. When
	// nothing changed it is the caller's own slice, returned unchanged and not copied.
	JPEG []byte

	// SDRLinear is the linearisation of the pixels stored in JPEG, before the codec's own
	// quantisation. THE GAIN MAP MUST BE COMPUTED FROM THIS, not from the image passed
	// in. When nothing changed it is the caller's own image, returned unchanged.
	SDRLinear *imaging.Image

	// Changed reports whether any pixel's stored code moved. False means JPEG and
	// SDRLinear are the inputs by identity, so a caller can skip re-encoding downstream
	// work on that basis.
	Changed bool

	// DroppedSegments names JPEG metadata not carried across the re-encode, e.g.
	// "APP2/MPF". Empty when nothing was dropped or nothing was re-encoded.
	DroppedSegments []string

	// Stats is the measured account of what was done, on both sides of the trade.
	Stats Stats
}

// Stats is the measured record of one call. Every field is a measurement, not an estimate:
// the point is that the trade this package makes can be judged per image instead of
// assumed to be worth it.
type Stats struct {
	// Space and Quality echo the settings the numbers below were produced under.
	Space   color.Space
	Quality int

	// AnchorGains are the per-channel multipliers that put the RAW on the JPEG's scale.
	AnchorGains [3]float64

	// Pixels is the frame size the fractions below are over.
	Pixels int

	// ClippedFrac is the fraction of the frame with at least one channel at or above
	// [Options.ClipCode]; FullyClippedFrac has all three, PartlyClippedFrac one or two.
	// Partly-clipped pixels usually outnumber fully-clipped ones several times over, and
	// they are the ones a per-channel reconstruction turns magenta.
	ClippedFrac       float64
	FullyClippedFrac  float64
	PartlyClippedFrac float64

	// BlendedFrac is the fraction of the frame where the blend weight was non-zero, i.e.
	// where the output was allowed to differ at all. ChangedFrac is the fraction where an
	// stored 8-bit code actually moved.
	BlendedFrac float64
	ChangedFrac float64

	// RepairedFrac is the fraction of the *frame* that was both clipped and changed: the
	// headline "how much of the picture did this fix".
	RepairedFrac float64

	// UnclippedChangedFrac is the fraction of never-clipped pixels whose stored code
	// moved, and UnclippedMeanAbs / UnclippedP999Abs / UnclippedMaxAbs describe by how
	// much, in 8-bit code values, over those that moved. This is the do-no-harm account:
	// a repair that quietly rewrites the rest of the frame is not a repair.
	UnclippedChangedFrac float64
	UnclippedMeanAbs     float64
	UnclippedP999Abs     int
	UnclippedMaxAbs      int

	// RepairedCodeRange and RepairedStdDev measure the structure now present inside the
	// fully-clipped regions, as the 0.1-99.9 percentile spread and the standard deviation
	// of the mean channel code there. The *Before figures are the same statistics on the
	// input, and are near zero by construction: a fully clipped region is flat. The
	// difference is the whole product.
	RepairedCodeRange       float64
	RepairedCodeRangeBefore float64
	RepairedStdDev          float64
	RepairedStdDevBefore    float64

	// ReclippedFrac is the fraction of fully-clipped source pixels still at code 255
	// after reconstruction: scene levels above the shoulder's top, which stay flat.
	ReclippedFrac float64

	// AvailableStopsP999 and AvailableStopsSpread describe what the RAW actually holds
	// inside the fully-clipped regions, before any compression: the 99.9th percentile of
	// the reconstructed level in stops above the old white point, and the 0.1-99.9 spread
	// of it. They separate the two reasons a repair can come back flat. Spread near zero
	// means the RAW was clipped there too and there was never anything to recover, which
	// is not a failure of this package and cannot be fixed by tuning it; spread large with
	// RepairedCodeRange small means the tone curve crushed real detail, which can.
	AvailableStopsP999   float64
	AvailableStopsSpread float64

	// Knee echoes [Options.Knee]; MaxLevel is the encoded reconstructed level the
	// shoulder was capped at, and ShoulderStops is log2 of it — the compression the
	// brightest recovered pixels went through.
	Knee          float64
	MaxLevel      float64
	ShoulderStops float64

	// ExtraGainStopsMax and ExtraGainStopsMean are how much darker the new base is where
	// it changed, in stops of luminance. A gain map recomputed against
	// [Result.SDRLinear] absorbs exactly this, so it is also the extra headroom the HDR
	// rendition now needs — and, if the gain map is *not* recomputed, exactly the amount
	// by which the highlights will be over-brightened.
	ExtraGainStopsMax  float64
	ExtraGainStopsMean float64

	// AboveRawLinearLimitFrac is the fraction of clipped pixels whose RAW value sits above
	// [Options.RawLinearLimit], where LibRaw's highlight blending is no longer strictly
	// linear. Zero when the limit was not supplied. See the package doc for what it means
	// for the numbers above.
	AboveRawLinearLimitFrac float64

	// BytesBefore and BytesAfter are the base JPEG's size either side of the re-encode,
	// and MetadataBytes is how much of BytesAfter is carried metadata. DroppedSegments
	// names what was not carried.
	BytesBefore     int
	BytesAfter      int
	MetadataBytes   int
	DroppedSegments []string
}

// Tuning constants that are not [Options] fields, because there is no image for which a
// caller would want a different value and every extra dial is another thing to get wrong.
const (
	// ratioGateLo/Hi weight the local ratio measurement toward bright pixels: the field
	// is used to extrapolate *into* highlights, so it should be fitted on the run-up to
	// them, not on the midtones where the camera's tone curve is doing something else.
	ratioGateLo = 0.30
	ratioGateHi = 0.85
	// ratioFloor keeps darker pixels contributing a little, so a cell that contains no
	// bright pixel at all still has a measurement instead of a hole.
	ratioFloor = 0.05
	// ratioMin/Max bound a single pixel's ratio. Without them one near-black pixel where
	// the RAW happens to be smaller still can contribute a ratio of thousands and drag a
	// whole cell's weighted mean with it.
	ratioMin = 0.05
	ratioMax = 20.0
	// rawFloor is the scaled RAW value below which the ratio is noise over noise.
	rawFloor = 1e-3
	// minWeightFrac is the share of a cell's pixels that must have contributed before the
	// cell's own measurement is trusted outright rather than mixed with the coarser
	// level's. A quarter is enough to average out sensor noise and low enough that a cell
	// straddling a highlight's edge still speaks for itself.
	minWeightFrac = 0.25
	// levelBins/levelTop discretise the reconstructed level for the quantile that caps
	// the shoulder. The top is 2 stops above the old clipping point; anything beyond that
	// lands in the overflow bin and is represented by the tracked maximum.
	levelBins = 3000
	levelTop  = 4.0
)

// Apply reconstructs clipped highlights in the base JPEG and returns a new base plus the
// linear SDR image that goes with it.
//
// sdrLinear must be the linearisation of baseJPEG's own pixels and rawLinear the
// registered, same-size linear RAW; both in [color.WorkingSpace]. o.Space is the space
// baseJPEG's *encoded* pixels are in.
//
// With [Options.Enabled] false, or when the frame has no clipped pixels, or when
// reconstruction moved no stored code, Apply returns the caller's own baseJPEG and
// sdrLinear by identity and does not re-encode anything. That is the same guarantee the
// pipeline had before this package existed, and it is why the call is safe to make
// unconditionally.
//
// See the package doc: [Result.SDRLinear] must be what the gain map is computed from.
func Apply(baseJPEG []byte, sdrLinear, rawLinear *imaging.Image, o Options) (Result, error) {
	o.normalize()
	passthrough := Result{JPEG: baseJPEG, SDRLinear: sdrLinear}
	if !o.Enabled {
		return passthrough, nil
	}
	if err := checkInputs(baseJPEG, sdrLinear, o); err != nil {
		return Result{}, err
	}
	if rawLinear == nil {
		return Result{}, fmt.Errorf("%w: rawLinear is nil", ErrBadInput)
	}
	if err := rawLinear.Validate(); err != nil {
		return Result{}, fmt.Errorf("%w: rawLinear: %w", ErrBadInput, err)
	}
	if rawLinear.W != sdrLinear.W || rawLinear.H != sdrLinear.H {
		return Result{}, fmt.Errorf("%w: sdr %dx%d, raw %dx%d", ErrDimMismatch,
			sdrLinear.W, sdrLinear.H, rawLinear.W, rawLinear.H)
	}

	w, h := sdrLinear.W, sdrLinear.H
	st := Stats{
		Space:       o.Space,
		Quality:     o.Quality,
		Pixels:      w * h,
		Knee:        o.Knee,
		BytesBefore: len(baseJPEG),
	}

	// The encoded SDR is needed by every pass below, and encoding is the expensive part
	// of each of them (a transfer function per channel per pixel). Paying for it once and
	// keeping the buffer is the difference between three passes and one.
	enc := make([]float32, len(sdrLinear.Pix))
	if err := color.EncodeRGB(enc, sdrLinear.Pix, o.Space); err != nil {
		return Result{}, fmt.Errorf("basefix: encode source: %w", err)
	}

	clipped, fully := countClipped(enc, o.ClipCode)
	st.ClippedFrac = float64(clipped) / float64(w*h)
	st.FullyClippedFrac = float64(fully) / float64(w*h)
	st.PartlyClippedFrac = float64(clipped-fully) / float64(w*h)
	if clipped == 0 {
		// Nothing to reconstruct: skip the work *and* the re-encode. An image the camera
		// did not clip is one this package must leave exactly alone.
		passthrough.Stats = st
		return passthrough, nil
	}

	gains := anchorGains(sdrLinear, rawLinear)
	st.AnchorGains = gains

	q := ratioField(enc, sdrLinear, rawLinear, gains, o)
	eRec, headroom, level := reconstruct(enc, sdrLinear, rawLinear, q, gains, o)
	st.MaxLevel = level
	sh := newShoulder(o.Knee, level)
	st.ShoulderStops = sh.headroom()

	img, out, tal := render(enc, sdrLinear, rawLinear, eRec, headroom, q, gains, level, o)
	tal.fill(&st, w*h, o)
	if tal.changed == 0 {
		// The reconstruction resolved to the identity — every stored code came back the
		// same. Returning the original bytes rather than a re-encode of identical pixels
		// keeps the codec's own losses off an image that gained nothing from them.
		passthrough.Stats = st
		return passthrough, nil
	}

	segs, dropped, err := carrySegments(baseJPEG)
	if err != nil {
		return Result{}, err
	}
	data, err := encodeRGBA(img, o.Quality, segs)
	if err != nil {
		return Result{}, err
	}
	st.BytesAfter = len(data)
	st.MetadataBytes = segBytes(segs)
	st.DroppedSegments = dropped
	return Result{
		JPEG:            data,
		SDRLinear:       out,
		Changed:         true,
		DroppedSegments: dropped,
		Stats:           st,
	}, nil
}

// countClipped counts pixels with at least one, and with all three, channels at or above
// the clip code.
func countClipped(enc []float32, clipCode int) (any1, all3 int) {
	var mu sync.Mutex
	n := len(enc) / 3
	imaging.ParallelBands(n, func(lo, hi int) {
		var a, b int
		for p := lo; p < hi; p++ {
			switch clippedChannels(enc[p*3:p*3+3], clipCode) {
			case 0:
			case 3:
				a++
				b++
			default:
				a++
			}
		}
		mu.Lock()
		any1 += a
		all3 += b
		mu.Unlock()
	})
	return any1, all3
}

// ratioField measures the local, per-channel correction q = sdr / (gain*raw) on unclipped
// samples and fills it across the clipped regions from their own boundaries.
//
// The reason this is local rather than a single fitted response curve: the pixels that
// survive unclipped near a highlight are a *selected* population — the ones the camera's
// rendering happened to keep under 255 — so a global fit of sdr against raw near white is
// biased by the selection, measurably so (on these samples the fitted response turns over
// and starts decreasing). Fitting the correction locally sidesteps the question entirely.
// Every clipped region is repaired using the ratio measured immediately around it, which
// is also what makes the seam match: at the boundary the reconstruction is, by
// construction, what the JPEG already shows.
func ratioField(enc []float32, sdr, raw *imaging.Image, gains [3]float64, o Options) [3]*grid {
	w, h := sdr.W, sdr.H
	var mu sync.Mutex
	tot := [3]*accumulator{
		newAccumulator(w, h, o.RatioScale),
		newAccumulator(w, h, o.RatioScale),
		newAccumulator(w, h, o.RatioScale),
	}
	imaging.ParallelRows(h, func(y0, y1 int) {
		loc := [3]*accumulator{
			newAccumulator(w, h, o.RatioScale),
			newAccumulator(w, h, o.RatioScale),
			newAccumulator(w, h, o.RatioScale),
		}
		for y := y0; y < y1; y++ {
			for x := range w {
				i := (y*w + x) * 3
				lvl := math.Max(math.Max(float64(enc[i]), float64(enc[i+1])), float64(enc[i+2]))
				weight := ratioFloor + (1-ratioFloor)*xmath.Smoothstep(ratioGateLo, ratioGateHi, lvl)
				idx := loc[0].cell(x, y)
				for c := range 3 {
					if int(code8(float64(enc[i+c]))) >= o.ClipCode {
						continue // no information: this channel is pinned to white
					}
					rv := gains[c] * float64(raw.Pix[i+c])
					sv := float64(sdr.Pix[i+c])
					if rv < rawFloor || sv <= 0 {
						continue
					}
					loc[c].add(idx, xmath.Clamp(sv/rv, ratioMin, ratioMax), weight)
				}
			}
		}
		mu.Lock()
		for c := range 3 {
			tot[c].merge(loc[c])
		}
		mu.Unlock()
	})

	minWeight := minWeightFrac * float64(o.RatioScale*o.RatioScale)
	var out [3]*grid
	for c := range 3 {
		out[c] = tot[c].fill(minWeight, 1)
		out[c].blur(o.RatioBlur)
	}
	return out
}

// reconstruct evaluates the composite over the frame and returns, per pixel, the encoded
// level it reaches; a low-resolution field of the largest such level in each
// neighbourhood; and the global cap on that field.
//
// The neighbourhood field is the answer to a problem that is easy to get wrong: how much
// to compress the highlights. Compressing by the frame's worst case darkens every
// highlight in the picture to buy range for one of them. Compressing per pixel by that
// pixel's own reconstructed level is worse — it is not monotone, so a brighter pixel can
// render darker than its neighbour and every blown region grows a bright rim. Taking the
// maximum over a neighbourhood and smoothing it gives a compression that is proportionate
// to what is locally there, and varies slowly enough not to be visible as anything but a
// gentle local roll-off.
func reconstruct(enc []float32, sdr, raw *imaging.Image, q [3]*grid, gains [3]float64, o Options) (eRec []float32, headroom *grid, level float64) {
	w, h := raw.W, raw.H
	eRec = make([]float32, w*h)
	var mu sync.Mutex
	hg := newGrid(w, h, o.RatioScale)
	var hist [levelBins + 1]int64
	var maxLevel float64
	var total int64

	fromWorking := o.Space.FromWorking()
	imaging.ParallelRows(h, func(y0, y1 int) {
		loc := newGrid(w, h, o.RatioScale)
		var lh [levelBins + 1]int64
		var lmax float64
		var ln int64
		for y := y0; y < y1; y++ {
			for x := range w {
				i := (y*w + x) * 3
				ep := enc[i : i+3 : i+3]
				clipped := anyClipped(ep, o.ClipCode)
				// Where nothing is clipped the composite *is* the source, so its level is
				// already in enc. Reading it back is both cheaper than a transfer call and
				// exactly consistent with what the render pass compares against.
				e := math.Max(math.Max(float64(ep[0]), float64(ep[1])), float64(ep[2]))
				if clipped {
					src := sourceLinear(sdr.Pix[i:i+3:i+3], fromWorking)
					c := compositeLinear(ep, src, raw.Pix[i:i+3:i+3], q, gains, x, y, fromWorking, o.ClipCode)
					lvl := math.Max(math.Max(c[0], c[1]), c[2])
					e = 0
					if lvl > 0 {
						e = float64(o.Space.Encode(float32(lvl)))
					}
				}
				eRec[y*w+x] = float32(e)
				loc.putMax(x, y, e)

				// The quantile is taken over the pixels the shoulder actually has to
				// accommodate: clipped ones that reconstructed above the old white point.
				if e > 1 && clipped {
					lmax = math.Max(lmax, e)
					ln++
					lh[levelBin(e)]++
				}
			}
		}
		mu.Lock()
		hg.mergeMax(loc)
		for i := range lh {
			hist[i] += lh[i]
		}
		maxLevel = math.Max(maxLevel, lmax)
		total += ln
		mu.Unlock()
	})
	// The blur below runs two box passes of radius RatioBlur, so its support is ±2·radius;
	// dilating by one cell more than that makes the smoothed field an upper envelope of the
	// levels it was built from, including under the bilinear read-back. See [grid.dilate].
	hg.dilate(2*o.RatioBlur + 1)
	hg.blur(o.RatioBlur)

	switch {
	case o.MaxLevel > 0:
		level = math.Max(o.MaxLevel, 1)
	case total == 0:
		level = 1
	default:
		level = levelQuantile(hist[:], total, o.MaxLevelQuantile, maxLevel)
	}
	return eRec, hg, level
}

// levelBin maps an encoded level onto the quantile histogram, with everything past
// levelTop in the overflow bin.
func levelBin(e float64) int {
	if e >= levelTop {
		return levelBins
	}
	b := int((e - 1) / (levelTop - 1) * levelBins)
	return xmath.Clamp(b, 0, levelBins-1)
}

// levelQuantile reads the requested quantile back out of the histogram, falling back to
// the tracked maximum when the quantile lands in the overflow bin.
func levelQuantile(hist []int64, total int64, quantile, maxSeen float64) float64 {
	want := int64(math.Ceil(quantile * float64(total)))
	want = max(want, 1)
	var cum int64
	for b := range levelBins {
		cum += hist[b]
		if cum >= want {
			return 1 + (float64(b)+1)/levelBins*(levelTop-1)
		}
	}
	return math.Max(maxSeen, 1)
}

// reconMove computes the reconstructed triple for one pixel in the *space's* linear
// coordinates: the RAW, put on the JPEG's scale by the anchor gains, corrected by the
// local ratio field, and rotated out of the working space. Negative values are clamped
// away; the RAW's black-point subtraction can leave them and they are meaningless as a
// colour.
func reconMove(rawPix []float32, q [3]*grid, gains [3]float64, x, y int, m color.Matrix3) (float64, float64, float64) {
	r := math.Max(q[0].at(x, y)*gains[0]*float64(rawPix[0]), 0)
	g := math.Max(q[1].at(x, y)*gains[1]*float64(rawPix[1]), 0)
	b := math.Max(q[2].at(x, y)*gains[2]*float64(rawPix[2]), 0)
	return m.Apply(r, g, b)
}

// sourceLinear rotates one working-space pixel into the encoding space's linear
// coordinates, which is where every comparison and blend in this package happens.
func sourceLinear(sdrPix []float32, m color.Matrix3) [3]float64 {
	r, g, b := m.Apply(float64(sdrPix[0]), float64(sdrPix[1]), float64(sdrPix[2]))
	return [3]float64{r, g, b}
}

// compositeLinear is the pixel this package actually renders: the JPEG's own channels
// wherever the JPEG still has information, and the RAW-derived reconstruction only in the
// channels that are pinned at white.
//
// This is the single most important decision in the package, and the obvious alternative
// is wrong. Replacing the whole pixel with the reconstruction wherever the blend is open
// — which is what "fade the repair in as the pixel approaches white" naturally becomes —
// means every near-white pixel is rewritten with a colour derived from a *different
// exposure of the scene*, registered to it only approximately. On these samples that moved
// unclipped pixels by up to 237 code values: at a high-contrast edge the RAW and the JPEG
// simply do not agree about which side of the edge a pixel is on, and the reconstruction
// confidently supplies the wrong side. Measured detail is never a thing to improve upon.
//
// Compositing per channel also makes the seam correct rather than merely smooth. The ratio
// field q is fitted on unclipped channels in the same neighbourhood, so at the boundary of
// a blown region the reconstructed channel arrives at very nearly the value the JPEG
// already shows for its unclipped neighbour; and the channels that were never clipped are
// not approached from either side, they are simply kept.
//
// max(rec, src) rather than rec: a clipped channel is known to be at least white, so a
// reconstruction that comes back below white is a registration or ratio failure and must
// not be allowed to punch a dark hole in a blown highlight.
func compositeLinear(encPix []float32, src [3]float64, rawPix []float32, q [3]*grid,
	gains [3]float64, x, y int, m color.Matrix3, clipCode int,
) [3]float64 {
	if !anyClipped(encPix, clipCode) {
		return src
	}
	rr, rg, rb := reconMove(rawPix, q, gains, x, y, m)
	rec := [3]float64{rr, rg, rb}
	out := src
	for c := range 3 {
		if int(code8(float64(encPix[c]))) >= clipCode {
			out[c] = math.Max(rec[c], src[c])
		}
	}
	return out
}

// anyClipped reports whether any channel of an encoded triple is at or above the clip code.
func anyClipped(e []float32, clipCode int) bool {
	return int(code8(float64(e[0]))) >= clipCode ||
		int(code8(float64(e[1]))) >= clipCode ||
		int(code8(float64(e[2]))) >= clipCode
}

// clippedChannels counts how many of an encoded triple's channels are at or above the clip
// code.
func clippedChannels(e []float32, clipCode int) (n int) {
	for k := range 3 {
		if int(code8(float64(e[k]))) >= clipCode {
			n++
		}
	}
	return n
}
