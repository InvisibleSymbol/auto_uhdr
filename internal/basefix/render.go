package basefix

import (
	"image"
	"math"
	"sync"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/xmath"
)

// tally is the per-band measurement the render pass accumulates. Everything [Stats]
// reports about pixels is counted here, on the same pass that writes them, so the numbers
// describe the bytes that were actually stored rather than a re-derivation of them.
type tally struct {
	clipped       int64
	fullyClipped  int64
	blended       int64
	changed       int64
	repaired      int64
	unclipped     int64
	unclippedMove int64
	unclippedSum  float64
	// deltaHist counts |Δcode| (largest of the three channels) over never-clipped pixels
	// that moved. A mean alone hides the tail, and the tail is where a reader would
	// notice.
	deltaHist [256]int64
	// beforeHist and afterHist hold the mean channel code over fully-clipped source
	// pixels, either side of the repair. Fully clipped is the honest population for
	// "was there structure here": there was none, by definition.
	beforeHist [256]int64
	afterHist  [256]int64
	reclipped  int64
	// availHist bins log2 of the reconstructed linear level over fully-clipped pixels, so
	// "how much was there to recover" is measured on the same pass as "how much came back".
	availHist  [availBins]int64
	availCount int64
	gainSum    float64
	gainMax    float64
	gainCount  int64
	aboveLimit int64
}

func (t *tally) merge(b *tally) {
	t.clipped += b.clipped
	t.fullyClipped += b.fullyClipped
	t.blended += b.blended
	t.changed += b.changed
	t.repaired += b.repaired
	t.unclipped += b.unclipped
	t.unclippedMove += b.unclippedMove
	t.unclippedSum += b.unclippedSum
	for i := range t.deltaHist {
		t.deltaHist[i] += b.deltaHist[i]
		t.beforeHist[i] += b.beforeHist[i]
		t.afterHist[i] += b.afterHist[i]
	}
	t.reclipped += b.reclipped
	for i := range t.availHist {
		t.availHist[i] += b.availHist[i]
	}
	t.availCount += b.availCount
	t.gainSum += b.gainSum
	t.gainMax = math.Max(t.gainMax, b.gainMax)
	t.gainCount += b.gainCount
	t.aboveLimit += b.aboveLimit
}

// fill turns the tally into the reported statistics.
func (t *tally) fill(st *Stats, pixels int, o Options) {
	n := float64(pixels)
	st.BlendedFrac = float64(t.blended) / n
	st.ChangedFrac = float64(t.changed) / n
	st.RepairedFrac = float64(t.repaired) / n
	if t.unclipped > 0 {
		st.UnclippedChangedFrac = float64(t.unclippedMove) / float64(t.unclipped)
	}
	if t.unclippedMove > 0 {
		st.UnclippedMeanAbs = t.unclippedSum / float64(t.unclippedMove)
		st.UnclippedP999Abs = histQuantile(t.deltaHist[:], t.unclippedMove, 0.999)
		st.UnclippedMaxAbs = histMax(t.deltaHist[:])
	}
	if t.fullyClipped > 0 {
		st.RepairedCodeRangeBefore = histSpread(t.beforeHist[:], t.fullyClipped)
		st.RepairedCodeRange = histSpread(t.afterHist[:], t.fullyClipped)
		st.RepairedStdDevBefore = histStdDev(t.beforeHist[:], t.fullyClipped)
		st.RepairedStdDev = histStdDev(t.afterHist[:], t.fullyClipped)
		st.ReclippedFrac = float64(t.reclipped) / float64(t.fullyClipped)
	}
	if t.availCount > 0 {
		hi := availStops(histQuantile(t.availHist[:], t.availCount, 0.999))
		lo := availStops(histQuantile(t.availHist[:], t.availCount, 0.001))
		st.AvailableStopsP999 = hi
		st.AvailableStopsSpread = hi - lo
	}
	if t.gainCount > 0 {
		st.ExtraGainStopsMean = t.gainSum / float64(t.gainCount)
		st.ExtraGainStopsMax = t.gainMax
	}
	if o.RawLinearLimit > 0 && t.clipped > 0 {
		st.AboveRawLinearLimitFrac = float64(t.aboveLimit) / float64(t.clipped)
	}
}

// render is the pass that writes pixels: it applies the shoulder to the composite, blends
// the result over the original, quantises to 8 bits, and tallies what it did.
//
// Three things about it are load-bearing.
//
// A pixel is touched at all only if it is clipped or sits above the knee. Below the knee
// an unclipped pixel is the identity by construction — the shoulder is the identity there,
// there is no clipped channel to substitute, and the desaturation term is zero — so it is
// short-circuited rather than recomputed and found equal.
//
// What varies across the frame is how hard the shoulder works, not whether the pixel is
// replaced. [compositeLinear] has already decided that; the shoulder's only job is to fit
// the result into 0-1, and the *only* thing it does to a never-clipped pixel is scale all
// three of its channels by one common factor below 1. That bounds the damage: a pixel's
// top channel cannot move further than (1 - Knee) in encoded units, its hue cannot move at
// all, and the mapping is monotone, so the output cannot invert against the input.
//
// Where the pixel is left alone, the original linear sample is copied through by value and
// its code taken from the original encoded value. Not "recomputed and found equal" —
// copied, so that "unchanged pixels come back bit-identical" is a property of the code
// rather than a claim about floating-point round trips.
func render(enc []float32, sdr, raw *imaging.Image, eRec []float32, headroom *grid,
	q [3]*grid, gains [3]float64, level float64, o Options,
) (*image.RGBA, *imaging.Image, *tally) {
	w, h := sdr.W, sdr.H
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	out := imaging.New(w, h)
	total := &tally{}
	var mu sync.Mutex

	fromWorking := o.Space.FromWorking()
	toWorking := o.Space.ToWorking()
	lw := o.Space.LumaWeights()
	// dec inverts the 8-bit quantisation exactly, for the linear image that has to agree
	// with the stored codes. 256 entries, so it is a table rather than a transfer call.
	var dec [256]float64
	for i := range dec {
		dec[i] = float64(o.Space.Decode(float32(i) / 255))
	}

	imaging.ParallelRows(h, func(y0, y1 int) {
		t := &tally{}
		for y := y0; y < y1; y++ {
			for x := range w {
				p := y*w + x
				i := p * 3
				d := img.PixOffset(x, y)
				src := enc[i : i+3 : i+3]

				nclip := clippedChannels(src, o.ClipCode)
				switch nclip {
				case 0:
					t.unclipped++
				case 3:
					t.clipped++
					t.fullyClipped++
				default:
					t.clipped++
				}

				var before [3]uint8
				for c := range 3 {
					before[c] = code8(float64(src[c]))
				}
				srcLevel := math.Max(math.Max(float64(src[0]), float64(src[1])), float64(src[2]))
				// hr is how far above the old clipping point the reconstruction reaches
				// anywhere in this neighbourhood. It does two jobs: it closes the blend
				// where there is nothing above white to recover, and it sets how hard the
				// shoulder has to work here. Compressing every highlight in the frame by
				// the frame's worst case is what makes highlight recovery look flat and
				// grey; compressing each neighbourhood by its own requirement, capped at
				// the global quantile so one hot region cannot run away, does not.
				hr := headroom.at(x, y)
				weight := xmath.Smoothstep(o.HeadroomLo, o.HeadroomHi, hr)

				after := before
				if weight > 0 && (nclip > 0 || srcLevel > o.Knee) {
					after = blendPixel(blendArgs{
						enc:         src,
						sdrLin:      sdr.Pix[i : i+3 : i+3],
						rawLin:      raw.Pix[i : i+3 : i+3],
						eRec:        float64(eRec[p]),
						weight:      weight,
						q:           q,
						gains:       gains,
						x:           x,
						y:           y,
						fromWorking: fromWorking,
						sh:          newShoulder(o.Knee, math.Min(hr, level)),
						o:           o,
					})
					t.blended++
				}

				moved := after != before
				if moved {
					t.changed++
					copy(img.Pix[d:d+3], after[:])
					lr, lg, lb := toWorking.Apply(dec[after[0]], dec[after[1]], dec[after[2]])
					out.Pix[i+0] = float32(lr)
					out.Pix[i+1] = float32(lg)
					out.Pix[i+2] = float32(lb)
				} else {
					for c := range 3 {
						img.Pix[d+c] = before[c]
						out.Pix[i+c] = sdr.Pix[i+c]
					}
				}
				img.Pix[d+3] = 0xFF

				t.record(nclip, before, after, moved, lw, dec, raw.Pix[i:i+3:i+3], float64(eRec[p]), o)
			}
		}
		mu.Lock()
		total.merge(t)
		mu.Unlock()
	})
	return img, out, total
}

// blendArgs bundles the per-pixel inputs of [blendPixel]; it exists only to keep the
// argument list of the hot function readable.
type blendArgs struct {
	enc            []float32
	sdrLin, rawLin []float32
	eRec           float64
	weight         float64
	q              [3]*grid
	gains          [3]float64
	x, y           int
	fromWorking    color.Matrix3
	sh             shoulder
	o              Options
}

// blendPixel produces the stored codes for one repaired pixel.
//
// The shoulder is applied to the composite's level and the three channels are then
// multiplied by the *single* factor that moves the level onto the compressed one. That is
// what keeps hue: compressing each channel separately would move a (255, 240, 200)
// highlight's channels by different proportions and turn it orange, which is precisely the
// fringing that makes naive highlight recovery obvious.
func blendPixel(a blendArgs) [3]uint8 {
	src := sourceLinear(a.sdrLin, a.fromWorking)
	c := compositeLinear(a.enc, src, a.rawLin, a.q, a.gains, a.x, a.y, a.fromWorking, a.o.ClipCode)
	lvl := math.Max(math.Max(c[0], c[1]), c[2])
	if lvl <= 1e-6 {
		return [3]uint8{
			code8(encodeIn(a.o, src[0])),
			code8(encodeIn(a.o, src[1])),
			code8(encodeIn(a.o, src[2])),
		}
	}

	target := decodeIn(a.o, a.sh.apply(a.eRec))
	f := target / lvl
	for k := range 3 {
		c[k] *= f
	}

	// Real highlights lose saturation as they approach the light source, and LibRaw's own
	// highlight blending has already rescaled chroma in this range. Left alone, a
	// recovered core comes out as a coloured blob where the camera showed white.
	if t := xmath.Smoothstep(a.o.DesatLo, a.o.DesatHi, a.eRec); t > 0 {
		for k := range 3 {
			c[k] = xmath.Lerp(c[k], target, t)
		}
	}

	var out [3]uint8
	for k := range 3 {
		out[k] = code8(encodeIn(a.o, xmath.Lerp(src[k], c[k], a.weight)))
	}
	return out
}

// encodeIn and decodeIn are the options' transfer function in float64, kept as one-liners
// so the conversions are written once rather than at every call site.
func encodeIn(o Options, v float64) float64 { return float64(o.Space.Encode(float32(v))) }
func decodeIn(o Options, v float64) float64 { return float64(o.Space.Decode(float32(v))) }

// record folds one pixel's outcome into the tally.
func (t *tally) record(nclip int, before, after [3]uint8, moved bool, lw [3]float64,
	dec [256]float64, rawLin []float32, eRec float64, o Options,
) {
	if nclip == 0 {
		if moved {
			t.unclippedMove++
			d := maxAbsDelta(before, after)
			t.unclippedSum += float64(d)
			t.deltaHist[d]++
		}
		return
	}
	if moved {
		t.repaired++
	}
	if o.RawLinearLimit > 0 {
		m := math.Max(math.Max(float64(rawLin[0]), float64(rawLin[1])), float64(rawLin[2]))
		if m > o.RawLinearLimit {
			t.aboveLimit++
		}
	}
	yb := lw[0]*dec[before[0]] + lw[1]*dec[before[1]] + lw[2]*dec[before[2]]
	ya := lw[0]*dec[after[0]] + lw[1]*dec[after[1]] + lw[2]*dec[after[2]]
	if yb > 0 && ya > 0 && ya < yb {
		s := math.Log2(yb / ya)
		t.gainSum += s
		t.gainMax = math.Max(t.gainMax, s)
		t.gainCount++
	}
	if nclip == 3 {
		t.beforeHist[meanCode(before)]++
		t.afterHist[meanCode(after)]++
		t.availHist[availBin(decodeIn(o, eRec))]++
		t.availCount++
		if after[0] == 255 && after[1] == 255 && after[2] == 255 {
			t.reclipped++
		}
	}
}

// availBins and availStopsTop discretise the "what was there to recover" histogram: 0 to 4
// stops above the old white point, which is past anything a consumer sensor holds after the
// black point is subtracted.
const (
	availBins     = 256
	availStopsTop = 4.0
)

// availBin maps a reconstructed linear level onto that histogram.
func availBin(lin float64) int {
	if lin <= 1 {
		return 0
	}
	return xmath.Clamp(int(math.Log2(lin)/availStopsTop*availBins), 0, availBins-1)
}

// availStops maps a bin back to its centre, in stops.
func availStops(bin int) float64 {
	return (float64(bin) + 0.5) / availBins * availStopsTop
}

// meanCode is the pixel's mean channel code, the scalar the repaired-region histograms are
// built on.
func meanCode(c [3]uint8) int {
	return (int(c[0]) + int(c[1]) + int(c[2]) + 1) / 3
}

// maxAbsDelta is the largest per-channel code movement between two pixels.
func maxAbsDelta(a, b [3]uint8) int {
	d := 0
	for c := range 3 {
		d = max(d, abs(int(a[c])-int(b[c])))
	}
	return d
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// histQuantile returns the smallest bin index whose cumulative count reaches the quantile.
func histQuantile(hist []int64, total int64, quantile float64) int {
	want := max(int64(math.Ceil(quantile*float64(total))), 1)
	var cum int64
	for b, n := range hist {
		cum += n
		if cum >= want {
			return b
		}
	}
	return len(hist) - 1
}

// histMax returns the largest bin index with a non-zero count.
func histMax(hist []int64) int {
	for b := len(hist) - 1; b >= 0; b-- {
		if hist[b] > 0 {
			return b
		}
	}
	return 0
}

// histSpread is the 0.1-99.9 percentile range: how many code values of structure the
// population covers, with the extreme tails excluded so a handful of pixels cannot make a
// flat region look textured.
func histSpread(hist []int64, total int64) float64 {
	if total <= 0 {
		return 0
	}
	lo := histQuantile(hist, total, 0.001)
	hi := histQuantile(hist, total, 0.999)
	return float64(hi - lo)
}

// histStdDev is the standard deviation of the histogram's values.
func histStdDev(hist []int64, total int64) float64 {
	if total <= 0 {
		return 0
	}
	var sum, sumSq float64
	for b, n := range hist {
		v := float64(b)
		sum += v * float64(n)
		sumSq += v * v * float64(n)
	}
	mean := sum / float64(total)
	variance := sumSq/float64(total) - mean*mean
	return math.Sqrt(math.Max(variance, 0))
}
