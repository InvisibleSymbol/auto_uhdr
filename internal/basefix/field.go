package basefix

import (
	"math"
	"slices"

	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/xmath"
)

// grid is a low-resolution scalar field over a full-resolution image: cell (gx,gy)
// covers the scale×scale block of source pixels at (gx*scale, gy*scale). It exists so
// the corrections this package derives — the camera-response ratio q, the headroom gate
// — are structurally incapable of carrying image detail: they are measured, filled and
// smoothed at 1/scale resolution and read back by bilinear interpolation.
type grid struct {
	w, h, scale int
	v           []float64 // len == w*h
}

// newGrid allocates the grid covering a w×h image at the given scale.
func newGrid(w, h, scale int) *grid {
	scale = max(scale, 1)
	gw, gh := (w+scale-1)/scale, (h+scale-1)/scale
	gw, gh = max(gw, 1), max(gh, 1)
	return &grid{w: gw, h: gh, scale: scale, v: make([]float64, gw*gh)}
}

// at samples the field at full-resolution pixel (x,y) with bilinear interpolation and
// border clamping. The half-pixel offsets place cell centres where the box they average
// actually sits, which is what stops the field from drifting by half a cell — visible as
// a lopsided repair on one side of every highlight.
func (g *grid) at(x, y int) float64 {
	fx := (float64(x)+0.5)/float64(g.scale) - 0.5
	fy := (float64(y)+0.5)/float64(g.scale) - 0.5
	fx = xmath.Clamp(fx, 0, float64(g.w-1))
	fy = xmath.Clamp(fy, 0, float64(g.h-1))
	x0, y0 := int(fx), int(fy)
	x1, y1 := min(x0+1, g.w-1), min(y0+1, g.h-1)
	tx, ty := fx-float64(x0), fy-float64(y0)
	v00, v10 := g.v[y0*g.w+x0], g.v[y0*g.w+x1]
	v01, v11 := g.v[y1*g.w+x0], g.v[y1*g.w+x1]
	return xmath.Lerp(xmath.Lerp(v00, v10, tx), xmath.Lerp(v01, v11, tx), ty)
}

// putMax raises the cell covering full-resolution pixel (x,y) to at least v. It is how the
// headroom field is built: the question that field answers is "is there anything above the
// clipping point around here", and the answer for a neighbourhood is the largest value in
// it, not the average — averaging a small bright core into a large dim cell would report
// no headroom exactly where the repair is needed most.
func (g *grid) putMax(x, y int, v float64) {
	gx := min(x/g.scale, g.w-1)
	gy := min(y/g.scale, g.h-1)
	i := gy*g.w + gx
	if v > g.v[i] {
		g.v[i] = v
	}
}

// mergeMax folds another grid of the same shape into g by taking the larger value in each
// cell, so per-band parallel accumulation gives the same answer as a single pass.
func (g *grid) mergeMax(b *grid) {
	for i, v := range b.v {
		if v > g.v[i] {
			g.v[i] = v
		}
	}
}

// dilate replaces every cell with the maximum over a (2·radius+1)² neighbourhood, as two
// separable passes.
//
// It exists to make [grid.blur] safe to run on a field of maxima. Blurring a maximum
// lowers it: a small bright blob inside one cell is averaged with its dark neighbours and
// the field comes back reporting less headroom than the blob actually has. Where that
// field is used as the top of a tone curve, the blob's own pixels then sit *above* their
// curve's top and are clamped flat — which is exactly the clipping the curve was there to
// avoid, reintroduced by the smoothing. Dilating by at least the blur's support first
// guarantees the smoothed field is an upper envelope: every cell inside the blur window is
// already ≥ the centre cell's value, so their average is too.
func (g *grid) dilate(radius int) {
	if radius < 1 {
		return
	}
	tmp := make([]float64, len(g.v))
	for y := range g.h {
		row := g.v[y*g.w : (y+1)*g.w]
		for x := range g.w {
			lo, hi := max(x-radius, 0), min(x+radius, g.w-1)
			m := row[lo]
			for i := lo + 1; i <= hi; i++ {
				m = math.Max(m, row[i])
			}
			tmp[y*g.w+x] = m
		}
	}
	for y := range g.h {
		lo, hi := max(y-radius, 0), min(y+radius, g.h-1)
		for x := range g.w {
			m := tmp[lo*g.w+x]
			for i := lo + 1; i <= hi; i++ {
				m = math.Max(m, tmp[i*g.w+x])
			}
			g.v[y*g.w+x] = m
		}
	}
}

// blur applies an iterated box blur in place. The grid is small, so this is cheap
// regardless of the source image's size.
func (g *grid) blur(radius int) {
	if radius < 1 {
		return
	}
	g.v = imaging.BoxBlurF(g.v, g.w, g.h, radius, 2)
}

// accumulator collects a weighted sum per grid cell, which fill then turns into a
// hole-free field. num holds Σ(weight·value) and den holds Σ(weight); a cell with den
// == 0 is a hole, which is exactly what a clipped region produces.
type accumulator struct {
	g        *grid
	num, den []float64
}

func newAccumulator(w, h, scale int) *accumulator {
	g := newGrid(w, h, scale)
	return &accumulator{g: g, num: make([]float64, g.w*g.h), den: make([]float64, g.w*g.h)}
}

// cell returns the index of the grid cell covering full-resolution pixel (x,y).
func (a *accumulator) cell(x, y int) int {
	gx := min(x/a.g.scale, a.g.w-1)
	gy := min(y/a.g.scale, a.g.h-1)
	return gy*a.g.w + gx
}

// add contributes one sample.
func (a *accumulator) add(idx int, value, weight float64) {
	a.num[idx] += value * weight
	a.den[idx] += weight
}

// merge folds another accumulator of the same shape into a, for per-band parallel
// accumulation.
func (a *accumulator) merge(b *accumulator) {
	for i := range a.num {
		a.num[i] += b.num[i]
		a.den[i] += b.den[i]
	}
}

// fill turns the accumulator into a hole-free grid by a push-pull pyramid: sums are
// pooled up a power-of-two pyramid until every level is dense ("pull"), then read back
// down, each level preferring its own average where it has enough weight and falling
// back to the coarser level's interpolated value where it does not ("push").
//
// This is what lets the ratio field be defined *inside* a blown-out sky at all. There is
// no measurement there by definition, so the value has to be an extrapolation of the
// measurements around the region's boundary, and a pyramid propagates those inward at a
// cost that does not depend on how big the region is. A plain wide blur cannot: the
// radius needed to cross the largest hole in the frame is the radius applied everywhere.
//
// fallback is used where the whole pyramid is empty. minWeight is the accumulated weight
// at which a level-0 cell is considered fully measured; coarser levels scale it by their
// footprint, so confidence means the same thing at every level.
func (a *accumulator) fill(minWeight, fallback float64) *grid {
	minWeight = max(minWeight, 1e-9)
	type level struct {
		w, h     int
		num, den []float64
	}
	levels := []level{{w: a.g.w, h: a.g.h, num: a.num, den: a.den}}
	for {
		p := levels[len(levels)-1]
		if p.w <= 1 && p.h <= 1 {
			break
		}
		nw, nh := max((p.w+1)/2, 1), max((p.h+1)/2, 1)
		nn, nd := make([]float64, nw*nh), make([]float64, nw*nh)
		for y := range p.h {
			for x := range p.w {
				i, j := y*p.w+x, (y/2)*nw+x/2
				nn[j] += p.num[i]
				nd[j] += p.den[i]
			}
		}
		levels = append(levels, level{w: nw, h: nh, num: nn, den: nd})
	}

	coarse := &grid{w: 1, h: 1, scale: 1, v: []float64{fallback}}
	for l := len(levels) - 1; l >= 0; l-- {
		p := levels[l]
		// A level-l cell covers 4^l level-0 cells, so the weight that means "fully
		// measured" grows with it. Without the scaling every level above the first
		// would report full confidence off a single stray sample.
		want := minWeight * math.Pow(4, float64(l))
		out := &grid{w: p.w, h: p.h, scale: 1, v: make([]float64, p.w*p.h)}
		// coarseAt maps this level's cell centre into the coarser level's grid. The
		// coarser level is half the size in each axis, hence the 0.5 scaling of the
		// centre coordinate.
		for y := range p.h {
			for x := range p.w {
				i := y*p.w + x
				up := coarse.sampleUnit((float64(x)+0.5)*0.5-0.5, (float64(y)+0.5)*0.5-0.5)
				if l == len(levels)-1 {
					up = fallback
				}
				c := min(p.den[i]/want, 1)
				v := up
				if p.den[i] > 0 {
					v = p.num[i] / p.den[i]
				}
				out.v[i] = xmath.Lerp(up, v, c)
			}
		}
		coarse = out
	}
	coarse.scale = a.g.scale
	return coarse
}

// sampleUnit bilinearly samples the grid in its own cell coordinates (unlike [grid.at],
// which works in full-resolution pixels). It is the pyramid's internal upsampler.
func (g *grid) sampleUnit(fx, fy float64) float64 {
	fx = xmath.Clamp(fx, 0, float64(g.w-1))
	fy = xmath.Clamp(fy, 0, float64(g.h-1))
	x0, y0 := int(fx), int(fy)
	x1, y1 := min(x0+1, g.w-1), min(y0+1, g.h-1)
	tx, ty := fx-float64(x0), fy-float64(y0)
	v00, v10 := g.v[y0*g.w+x0], g.v[y0*g.w+x1]
	v01, v11 := g.v[y1*g.w+x0], g.v[y1*g.w+x1]
	return xmath.Lerp(xmath.Lerp(v00, v10, tx), xmath.Lerp(v01, v11, tx), ty)
}

// anchorGains returns per-channel multipliers k with k[c]·raw[c] ≈ sdr[c] through the
// midtones, as the median of the per-pixel ratios over a luma-gated, strided sample.
//
// The median is not a refinement, it is the whole robustness story: the two images
// disagree wildly in the shadows (black-point and noise) and near white (the camera's
// shoulder), and a mean over either tail moves the anchor enough to shift the whole
// reconstruction. Everything the median cannot express — the tone curve's shape — is
// handled afterwards by the local ratio field, which is why a single number per channel
// is enough here.
func anchorGains(sdr, raw *imaging.Image) [3]float64 {
	const (
		loY = 0.12 // below this the JPEG's black point and noise dominate the ratio
		hiY = 0.90 // above this the camera's shoulder does
		// budget caps the sample count so the cost does not scale with sensor size.
		budget = 400000
	)
	w, h := sdr.W, sdr.H
	step := 1
	if n := w * h; n > budget {
		step = max(int(math.Sqrt(float64(n)/budget)), 1)
	}
	var ratios [3][]float64
	for c := range 3 {
		ratios[c] = make([]float64, 0, budget)
	}
	for y := 0; y < h; y += step {
		for x := 0; x < w; x += step {
			i := (y*w + x) * 3
			y709 := lumaOf(sdr.Pix[i], sdr.Pix[i+1], sdr.Pix[i+2])
			if y709 < loY || y709 > hiY {
				continue
			}
			for c := range 3 {
				rv, sv := float64(raw.Pix[i+c]), float64(sdr.Pix[i+c])
				if rv > 1e-4 && sv > 1e-4 {
					ratios[c] = append(ratios[c], sv/rv)
				}
			}
		}
	}
	var k [3]float64
	for c := range 3 {
		if len(ratios[c]) == 0 {
			k[c] = 1
			continue
		}
		slices.Sort(ratios[c])
		k[c] = ratios[c][len(ratios[c])/2]
	}
	return k
}
