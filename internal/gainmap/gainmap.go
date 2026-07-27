// Package gainmap computes an Ultra HDR gain map from an SDR-linear and an HDR-linear image,
// per the Android Ultra HDR / Adobe hdrgm math, plus reconstruction for validation.
//
// Encode (per pixel, linear inputs on a common scale):
//
//	pixelGainLog2 = log2((HDR + offHdr) / (SDR + offSdr))
//	logRecovery   = (pixelGainLog2 - minLog2) / (maxLog2 - minLog2)
//	encoded       = clamp(logRecovery, 0, 1)^gamma * 255
//
// Decode (what a player does at full headroom, weight=1):
//
//	logRecovery = (encoded/255)^(1/gamma)
//	logBoost    = minLog2*(1-logRecovery) + maxLog2*logRecovery
//	HDR         = (SDR + offSdr) * 2^(logBoost*weight) - offHdr
//
// # Non-finite input
//
// Every gain this package derives is sanitized before it is reduced: a NaN or ±Inf
// pixel gain is folded to 0 ("no boost", the value that makes a player show the SDR
// sample untouched). This is not cosmetic. Go's builtin min/max propagate NaN, and so
// do xmath.Clamp/Clamp01 which are built on them, so without the fold a single poisoned
// sample survives the per-channel max reduction, turns [Metadata.MaxLog2] into NaN, and
// every encoded byte becomes uint8(NaN) = 0 — a structurally valid gain map containing
// no HDR at all, plus a `GainMapMax="NaN"` in the emitted XMP. Folding at the sample
// keeps the damage local: one bad sample costs one bad sample. [Compute] therefore
// guarantees a fully finite [Metadata] for any input, and [Reconstruct] likewise
// sanitizes the metadata handed to it so a gain map parsed from a third-party file
// cannot produce NaN pixels.
//
// # MaxBoostStops is a ratio cap
//
// [Options.MaxBoostStops] bounds the SDR->HDR *ratio*, not the absolute HDR value; see
// its field documentation for what that costs a producer that caps the absolute value
// instead. [ComputeWithStats] returns a [Stats] saying how many samples the cap actually
// truncated, so that cost is measurable instead of silent.
//
// # Declared capacity is not the content maximum
//
// A renderer with display headroom D applies the map at weight
//
//	w = clamp((log2(D) - CapacityMin) / (CapacityMax - CapacityMin), 0, 1)
//
// so CapacityMax is a *denominator*, not a description of the content. Deriving it from
// the same gains an upstream strength multiplier scaled makes that multiplier divide out
// exactly, leaving the dial inert on every display below saturation. [Options.AppliedStrength]
// tells [Compute] what that multiplier was so the declared capacity can be normalised back
// to its strength-1.0 value; [Metadata.MaxLog2] still reports the true content maximum.
package gainmap

import (
	"errors"
	"math"
	"sync"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/xmath"
)

// ErrDimMismatch is returned when the SDR and HDR images differ in size.
var ErrDimMismatch = errors.New("gainmap: sdr and hdr dimensions differ")

// Options controls gain-map computation.
type Options struct {
	MultiChannel bool // true: 3-channel (RGB) gain map; false: single-channel (luminance)

	// MaxBoostStops caps the encoded content boost, in stops (log2). The quantity it
	// caps is the SDR->HDR *ratio* at each sample:
	//
	//	log2((HDR + OffsetHDR) / (SDR + OffsetSDR)) <= MaxBoostStops
	//
	// It is NOT a ceiling on the absolute HDR value. A sample whose SDR is 0.5 may still
	// reach ~0.5*2^MaxBoostStops, and a sample whose SDR is 1.0 may reach ~2^MaxBoostStops
	// — the same dial buys twice the light in the second case. The two readings coincide
	// only where SDR == 1.
	//
	// A producer that instead caps its absolute output at 2^MaxBoostStops (which is what
	// internal/hdrbuild's softShoulder does) therefore hands [Compute] samples this cap has
	// to truncate wherever SDR < 1: their required ratio exceeds MaxBoostStops, the encoder
	// clamps them to the ceiling, and the reconstructed highlight comes back dimmer than the
	// HDR image asked for. To make the two agree, the producer must compress in the same
	// ratio domain — cap the log2 boost applied to each sample, not the sample's value.
	// [ComputeWithStats] reports how many samples this cost, so the mismatch is measurable
	// rather than silent.
	//
	// 0 => derive the cap from the data, which never truncates.
	MaxBoostStops float64

	Gamma       float64 // map gamma (>0), default 1.0
	OffsetSDR   float64 // default 1/64
	OffsetHDR   float64 // default 1/64
	ScaleFactor int     // downsample factor per dimension (>=1), default 1
	// SmoothFrac low-pass filters the gain map by ~this fraction of the gain-map width. A gain map
	// must be low-frequency (a smooth boost; the SDR carries the detail) or per-pixel gain
	// discontinuities at edges produce halo/ringing artifacts when boosted. Default ~0.0025.
	SmoothFrac float64

	// AppliedStrength is the boost multiplier already applied upstream by the HDR renderer
	// (arw2uhdr's --strength). The declared HDR capacity [Metadata.CapacityMax] is divided
	// by it, so the capacity a file declares is the one it would declare at strength 1.0.
	// 0 or 1 means no normalisation; a non-finite or negative value is treated as 1.
	//
	// Without this, --strength cancels itself exactly. A conforming renderer weights the
	// map by w = clamp((log2(D) - CapacityMin) / (CapacityMax - CapacityMin), 0, 1) for
	// display headroom D. Upstream strength s scales every stored gain (g = s*g0), and
	// CapacityMax was derived from those same scaled gains, so below saturation
	//
	//	rendered = w*g = (log2(D) / (s*maxObs)) * s*g0 = log2(D) * g0 / maxObs
	//
	// — s divides out and the dial does nothing. Dividing the declared capacity by s
	// restores the strength-1.0 denominator, giving
	//
	//	rendered = min(log2(D)/maxObs, 1) * s * g0
	//
	// which is proportional to s at every headroom. At s == 1 the output is unchanged.
	//
	// Only the declared capacity is normalised: [Metadata.MaxLog2] (hdrgm:GainMapMax, the
	// content maximum) keeps reporting the true maximum of the stored map, which is what
	// the spec asks of it and what a decoder needs to invert the encoding.
	AppliedStrength float64

	// NeutralizeHighlights (MultiChannel only) blends each channel's gain toward the
	// luminance gain inside clipped highlights, over the linear-luma gate
	// [NeutralizeLo, NeutralizeHi]. In a blown-out region the JPEG carries no reliable
	// colour, so any per-channel gain there is a partial-clip artifact (a colour cast
	// on a white sky); neutralizing it makes the RGB map behave like the luminance map
	// exactly where per-channel colour cannot be trusted, while keeping full RGB colour
	// for genuinely coloured, unclipped highlights. Default true.
	NeutralizeHighlights       bool
	NeutralizeLo, NeutralizeHi float64 // default 0.90..0.97 (matches the recovery gate)

	// Space is the colour space the linear SDR and HDR pixels are expressed in. It is
	// used for exactly one thing: the relative-luminance weights behind the
	// single-channel (luminance) gain map and the [NeutralizeHighlights] gate. Those
	// weights are a property of the primaries, not a universal constant — Display P3's
	// green weight is 0.6917 against BT.709's 0.7152 — so computing luminance with the
	// wrong row of the RGB->XYZ matrix mis-weights every channel, and because the error
	// is per-channel it reads as a hue shift rather than a brightness one.
	//
	// The zero value ([color.Unknown]) and any space this build does not know resolve to
	// [color.WorkingSpace], which is the pipeline's linear BT.709 — the behaviour every
	// existing caller already gets.
	Space color.Space
}

// DefaultOptions returns spec-recommended defaults. SmoothFrac defaults to 0: gain-map smoothing
// is handled upstream by smoothing the display boost in hdrbuild (which preserves sharp recovery
// detail). A small SmoothFrac remains available as a safety net if needed.
func DefaultOptions() Options {
	return Options{MultiChannel: false, MaxBoostStops: 3.0, Gamma: 1.0,
		OffsetSDR: 1.0 / 64.0, OffsetHDR: 1.0 / 64.0, ScaleFactor: 1, SmoothFrac: 0,
		AppliedStrength:      1.0,
		NeutralizeHighlights: true, NeutralizeLo: 0.90, NeutralizeHi: 0.97,
		Space: color.WorkingSpace}
}

// lumaWeights resolves [Options.Space] to its relative-luminance coefficients. The zero
// value is [color.Unknown], whose weights are all zero — that would make every luminance
// exactly 0 — so an unset or unrecognised space falls back to the pipeline working space.
func (o Options) lumaWeights() [3]float64 {
	if !o.Space.Valid() {
		return color.WorkingSpace.LumaWeights()
	}
	return o.Space.LumaWeights()
}

// isFinite reports whether v is a real number: neither NaN nor ±Inf.
func isFinite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// finiteOr returns v when it is finite and fallback otherwise. Needed because the builtin
// min/max (and therefore xmath.Clamp/Clamp01) propagate NaN rather than reject it.
func finiteOr(v, fallback float64) float64 {
	if isFinite(v) {
		return v
	}
	return fallback
}

// finite3 folds every non-finite element of a per-channel gain triple to 0 ("no boost").
func finite3(g [3]float64) [3]float64 {
	for c := range 3 {
		g[c] = finiteOr(g[c], 0)
	}
	return g
}

// normalize replaces out-of-domain and non-finite option values with their defaults. A
// NaN Gamma alone would make every encoded byte uint8(NaN) = 0, so this is not merely
// tidiness: it is what lets Compute promise a well-formed result for any input.
func (o *Options) normalize() {
	d := DefaultOptions()
	if !isFinite(o.Gamma) || o.Gamma <= 0 {
		o.Gamma = d.Gamma
	}
	if o.ScaleFactor < 1 {
		o.ScaleFactor = 1
	}
	if !isFinite(o.OffsetSDR) || o.OffsetSDR < 0 {
		o.OffsetSDR = d.OffsetSDR
	}
	if !isFinite(o.OffsetHDR) || o.OffsetHDR < 0 {
		o.OffsetHDR = d.OffsetHDR
	}
	if !isFinite(o.MaxBoostStops) {
		o.MaxBoostStops = 0 // 0 => derive the cap from the data
	}
	if !isFinite(o.SmoothFrac) {
		o.SmoothFrac = 0
	}
	// 0 ("unset") and any out-of-domain value mean "no normalisation", which is division
	// by 1 — so the encode path below never has to special-case it.
	if !isFinite(o.AppliedStrength) || o.AppliedStrength <= 0 {
		o.AppliedStrength = 1
	}
	if !isFinite(o.NeutralizeLo) || !isFinite(o.NeutralizeHi) {
		o.NeutralizeLo, o.NeutralizeHi = d.NeutralizeLo, d.NeutralizeHi
	}
}

// Metadata is the hdrgm gain-map metadata (log2 domain).
type Metadata struct {
	MultiChannel bool
	MinLog2      [3]float64
	MaxLog2      [3]float64
	Gamma        [3]float64
	OffsetSDR    [3]float64
	OffsetHDR    [3]float64
	CapacityMin  float64 // log2(min display boost)
	// CapacityMax is log2(max display boost): the headroom at which a renderer should
	// apply the map at full weight. [Compute] sets it to max(MaxLog2) / AppliedStrength,
	// i.e. the content maximum this scene would have reached at strength 1.0, so that
	// upstream strength scales rendered output instead of cancelling against the weight
	// (see [Options.AppliedStrength]). With AppliedStrength 1 it equals max(MaxLog2).
	CapacityMax float64
	BaseIsHDR   bool
}

// sanitized returns a copy of m with every field forced finite and in-domain. Metadata
// reaching [Reconstruct] may have been parsed out of a foreign file's XMP, where a NaN
// or a zero Gamma would otherwise turn every reconstructed pixel into NaN.
func (m Metadata) sanitized() Metadata {
	d := DefaultOptions()
	for c := range 3 {
		m.MinLog2[c] = finiteOr(m.MinLog2[c], 0)
		m.MaxLog2[c] = finiteOr(m.MaxLog2[c], 0)
		if !isFinite(m.Gamma[c]) || m.Gamma[c] <= 0 {
			m.Gamma[c] = d.Gamma
		}
		m.OffsetSDR[c] = finiteOr(m.OffsetSDR[c], d.OffsetSDR)
		m.OffsetHDR[c] = finiteOr(m.OffsetHDR[c], d.OffsetHDR)
	}
	m.CapacityMin = finiteOr(m.CapacityMin, 0)
	m.CapacityMax = finiteOr(m.CapacityMax, 0)
	return m
}

// Stats reports what [ComputeWithStats] had to give up while encoding. It exists because
// [Options.MaxBoostStops] caps a *ratio* while a producer such as internal/hdrbuild caps
// an absolute value (see the field docs): the two disagree wherever SDR < 1, and the
// disagreement is otherwise invisible — the encoder silently clamps the affected samples
// to 255 and the reconstructed highlight simply comes back dimmer than the HDR image asked
// for. Measured on real ARW+JPEG pairs with the shipped defaults: nothing is truncated at
// --strength 1.0 or 1.5, 0.0002%-0.0005% of samples on 2 of 7 scenes at --strength 2.0
// (worst single sample 13.1% dim), and 0.28% of samples at --strength 3.0 (worst single
// sample 53.6% dim) — small, but it grows with strength, so a caller that cares can now
// see it instead of guessing.
type Stats struct {
	Samples  int // source samples examined per channel (W*H)
	Channels int // 1 (luminance) or 3 (RGB)

	// Truncated counts, per channel, the source samples whose required boost exceeded the
	// encoded [Metadata.MaxLog2] and were therefore clamped to the top of the code range.
	// It is 0 for every channel when MaxBoostStops is 0 (cap derived from the data).
	Truncated [3]int
	// MaxRequiredLog2 is the largest boost the HDR image asked for, per channel, in stops
	// and before capping (never negative). Subtract [Metadata.MaxLog2] for the worst
	// overshoot; a positive difference means some sample lost that many stops.
	MaxRequiredLog2 [3]float64

	Saturated int // encoded gain-map bytes equal to 255, across all channels
	Bytes     int // total encoded gain-map bytes (== len(GainMap.Pix))
}

// TruncatedFrac is the fraction of encoded samples the ratio cap truncated, in [0,1].
func (s Stats) TruncatedFrac() float64 {
	n := s.Samples * s.Channels
	if n <= 0 {
		return 0
	}
	t := 0
	for c := range s.Channels {
		t += s.Truncated[c]
	}
	return float64(t) / float64(n)
}

// SaturatedFrac is the fraction of gain-map bytes sitting at 255, in [0,1]. Unlike
// [Stats.TruncatedFrac] this counts bytes after downsampling and smoothing, and a
// saturated byte is not by itself a defect: it is what the brightest sample in a map
// whose cap came from the data is supposed to be.
func (s Stats) SaturatedFrac() float64 {
	if s.Bytes <= 0 {
		return 0
	}
	return float64(s.Saturated) / float64(s.Bytes)
}

// GainMap holds the quantized gain-map image.
type GainMap struct {
	W, H     int
	Channels int     // 1 or 3
	Pix      []uint8 // len == W*H*Channels
	// ScaleFactor is the integer box-downsample factor [Compute] used per dimension, so
	// that [Reconstruct] can invert the binning exactly (W == ceil(sdrW/ScaleFactor)).
	// 0 means unknown — a map built by hand or parsed out of a file — and Reconstruct
	// then falls back to the resolution ratio.
	ScaleFactor int
}

// lum is the relative luminance of a linear RGB triple under the weights w, which come
// from the primaries the pixels are expressed in ([Options.lumaWeights]).
func lum(w [3]float64, r, g, b float32) float64 {
	return w[0]*float64(r) + w[1]*float64(g) + w[2]*float64(b)
}

// Compute builds the gain map + metadata from SDR-linear and HDR-linear images (same
// dimensions). It is [ComputeWithStats] without the statistics; prefer that one if you
// need to know whether [Options.MaxBoostStops] truncated anything.
func Compute(sdr, hdr *imaging.Image, o Options) (*GainMap, Metadata, error) {
	gm, meta, _, err := ComputeWithStats(sdr, hdr, o)
	return gm, meta, err
}

// ComputeWithStats is [Compute] plus a [Stats] describing what the encoding cost: how many
// samples the ratio cap truncated, how much boost was actually required, and how much of the
// encoded map is sitting at the top of the code range.
func ComputeWithStats(sdr, hdr *imaging.Image, o Options) (*GainMap, Metadata, Stats, error) {
	if sdr.W != hdr.W || sdr.H != hdr.H {
		return nil, Metadata{}, Stats{}, ErrDimMismatch
	}
	o.normalize()
	W, H := sdr.W, sdr.H
	nCh := 1
	if o.MultiChannel {
		nCh = 3
	}

	gainLog2 := func(s, h float64) float64 {
		return math.Log2((h + o.OffsetHDR) / (s + o.OffsetSDR))
	}
	lw := o.lumaWeights()
	// gainsAt returns the per-channel log2 gains at source pixel offset i, applying
	// highlight neutralization when enabled. Single-channel returns the luminance
	// gain in element 0. Both passes use it, so maxLog2 always bounds the encoded gains.
	//
	// Every return is routed through finite3: a non-finite pixel (a NaN from a negative
	// value upstream, a ±Inf from a zero or infinite one) has no meaningful boost, and
	// letting one through would poison maxObs for the entire image — see the package doc.
	gainsAt := func(i int) [3]float64 {
		if !o.MultiChannel {
			return finite3([3]float64{gainLog2(
				lum(lw, sdr.Pix[i], sdr.Pix[i+1], sdr.Pix[i+2]),
				lum(lw, hdr.Pix[i], hdr.Pix[i+1], hdr.Pix[i+2]))})
		}
		var g [3]float64
		if o.NeutralizeHighlights {
			ls := lum(lw, sdr.Pix[i], sdr.Pix[i+1], sdr.Pix[i+2])
			gLum := gainLog2(ls, lum(lw, hdr.Pix[i], hdr.Pix[i+1], hdr.Pix[i+2]))
			w := xmath.Smoothstep(o.NeutralizeLo, o.NeutralizeHi, ls)
			for c := range 3 {
				g[c] = xmath.Lerp(gainLog2(float64(sdr.Pix[i+c]), float64(hdr.Pix[i+c])), gLum, w)
			}
			return finite3(g)
		}
		for c := range 3 {
			g[c] = gainLog2(float64(sdr.Pix[i+c]), float64(hdr.Pix[i+c]))
		}
		return finite3(g)
	}

	// Pass 1: max observed (possibly neutralized) gain per channel -> maxLog2, plus a
	// count of the samples the cap will have to truncate. Rows split across cores; each
	// band folds into local accumulators merged once at the end.
	var maxObs [3]float64
	var nTrunc [3]int
	var mu sync.Mutex
	imaging.ParallelRows(H, func(y0, y1 int) {
		var localMax [3]float64
		var localTrunc [3]int
		for p := y0 * W; p < y1*W; p++ {
			g := gainsAt(p * 3)
			for c := range nCh {
				localMax[c] = max(localMax[c], g[c])
				if o.MaxBoostStops > 0 && g[c] > o.MaxBoostStops {
					localTrunc[c]++
				}
			}
		}
		mu.Lock()
		for c := range nCh {
			maxObs[c] = max(maxObs[c], localMax[c])
			nTrunc[c] += localTrunc[c]
		}
		mu.Unlock()
	})

	// minLog2 = 0 (HDR >= SDR in highlight-recovery); maxLog2 = min(observed, cap).
	boostCap := o.MaxBoostStops
	var meta Metadata
	meta.MultiChannel = o.MultiChannel
	for c := range 3 {
		mx := maxObs[c]
		if boostCap > 0 {
			mx = min(mx, boostCap)
		}
		mx = max(mx, 1e-6) // avoid a zero range
		meta.MinLog2[c] = 0
		meta.MaxLog2[c] = mx
		meta.Gamma[c] = o.Gamma
		meta.OffsetSDR[c] = o.OffsetSDR
		meta.OffsetHDR[c] = o.OffsetHDR
	}
	// The declared display capacity is deliberately NOT the content maximum: it is the
	// content maximum this scene would have produced at strength 1.0. See
	// [Options.AppliedStrength] for why tying it to the scaled maximum makes --strength
	// cancel itself. normalize() has already forced AppliedStrength > 0.
	meta.CapacityMin = 0
	meta.CapacityMax = max(meta.MaxLog2[0], meta.MaxLog2[1], meta.MaxLog2[2]) / o.AppliedStrength

	// Pass 2: encode (with optional integer box downsample). Output rows are disjoint.
	sf := o.ScaleFactor
	gw := (W + sf - 1) / sf
	gh := (H + sf - 1) / sf
	gm := &GainMap{W: gw, H: gh, Channels: nCh, Pix: make([]uint8, gw*gh*nCh), ScaleFactor: sf}

	encodeGain := func(g float64, c int) float64 {
		lr := (g - meta.MinLog2[c]) / (meta.MaxLog2[c] - meta.MinLog2[c])
		return math.Pow(xmath.Clamp01(lr), o.Gamma) * 255
	}

	imaging.ParallelRows(gh, func(gy0, gy1 int) {
		for gy := gy0; gy < gy1; gy++ {
			for gx := range gw {
				var acc [3]float64
				var cnt float64
				for dy := range sf {
					sy := gy*sf + dy
					if sy >= H {
						break
					}
					for dx := range sf {
						sx := gx*sf + dx
						if sx >= W {
							break
						}
						g := gainsAt((sy*W + sx) * 3)
						for c := range nCh {
							acc[c] += encodeGain(g[c], c)
						}
						cnt++
					}
				}
				gi := (gy*gw + gx) * nCh
				for c := range nCh {
					gm.Pix[gi+c] = uint8(acc[c]/cnt + 0.5)
				}
			}
		}
	})

	// Low-pass the gain map so it stays a smooth boost (removes edge halos/ringing).
	if o.SmoothFrac > 0 {
		blurGainMap(gm, int(o.SmoothFrac*float64(gw)+0.5))
	}

	// Saturation is counted on the finished map (after any blur), because that is the
	// map a player decodes.
	stats := Stats{Samples: W * H, Channels: nCh, Truncated: nTrunc,
		MaxRequiredLog2: maxObs, Bytes: len(gm.Pix)}
	for _, b := range gm.Pix {
		if b == 255 {
			stats.Saturated++
		}
	}
	return gm, meta, stats, nil
}

// blurGainMap applies a 3-fold separable box blur (≈ Gaussian) to each channel in place,
// reusing the shared imaging.BoxBlurF.
func blurGainMap(gm *GainMap, radius int) {
	if radius < 1 {
		return
	}
	w, h, ch := gm.W, gm.H, gm.Channels
	plane := make([]float64, w*h)
	for c := range ch {
		for i := range w * h {
			plane[i] = float64(gm.Pix[i*ch+c])
		}
		blurred := imaging.BoxBlurF(plane, w, h, radius, 3)
		for i := range w * h {
			gm.Pix[i*ch+c] = uint8(xmath.Clamp(blurred[i]+0.5, 0, 255))
		}
	}
}

// binIndex builds the full-resolution -> gain-map index table for one axis.
//
// [Compute] bins by integer division: gain-map cell v/sf box-averages source coordinates
// [v/sf*sf, v/sf*sf+sf). The exact nearest-neighbour inverse of that is v/sf, NOT the
// resolution ratio v*gmDim/full — the two agree only while full is a multiple of sf, and
// diverge on every coordinate past the first short bin otherwise. sf is trusted only when
// it actually reproduces gmDim for this axis; a gain map of unknown provenance (or one
// paired with a differently-sized SDR) falls back to the ratio, which is what a player
// would do.
func binIndex(full, gmDim, sf int) []int {
	if full < 1 {
		return nil
	}
	idx := make([]int, full)
	if gmDim < 1 {
		return idx
	}
	exact := sf >= 1 && (full+sf-1)/sf == gmDim
	for v := range idx {
		if exact {
			idx[v] = min(v/sf, gmDim-1)
		} else {
			idx[v] = min(v*gmDim/full, gmDim-1)
		}
	}
	return idx
}

// Reconstruct rebuilds an HDR-linear image from an SDR-linear image + gain map + metadata,
// at display weight (0..1). Used to validate the round-trip. The gain map is upsampled
// (nearest) to the SDR resolution, inverting [Compute]'s binning exactly when the gain map
// records the ScaleFactor it was built with.
func Reconstruct(sdr *imaging.Image, gm *GainMap, meta Metadata, weight float64) *imaging.Image {
	W, H := sdr.W, sdr.H
	out := imaging.New(W, H)
	meta = meta.sanitized()
	weight = finiteOr(weight, 0)
	rowBin := binIndex(H, gm.H, gm.ScaleFactor)
	colBin := binIndex(W, gm.W, gm.ScaleFactor)
	imaging.ParallelRows(H, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			gy := rowBin[y]
			for x := range W {
				gx := colBin[x]
				i := (y*W + x) * 3
				gi := (gy*gm.W + gx) * gm.Channels
				for c := range 3 {
					ci, gj := c, gi+c
					if gm.Channels == 1 {
						ci, gj = 0, gi
					}
					enc := float64(gm.Pix[gj]) / 255.0
					lr := math.Pow(enc, 1.0/meta.Gamma[ci])
					logBoost := meta.MinLog2[ci]*(1-lr) + meta.MaxLog2[ci]*lr
					h := (float64(sdr.Pix[i+c])+meta.OffsetSDR[ci])*math.Exp2(logBoost*weight) - meta.OffsetHDR[ci]
					out.Pix[i+c] = float32(max(finiteOr(h, 0), 0))
				}
			}
		}
	})
	return out
}

// ToImage renders the gain map as a viewable image (single-channel replicated to gray).
func (gm *GainMap) ToImage() *imaging.Image {
	im := imaging.New(gm.W, gm.H)
	for p := range gm.W * gm.H {
		if gm.Channels == 3 {
			im.Pix[p*3] = float32(gm.Pix[p*3]) / 255
			im.Pix[p*3+1] = float32(gm.Pix[p*3+1]) / 255
			im.Pix[p*3+2] = float32(gm.Pix[p*3+2]) / 255
		} else {
			v := float32(gm.Pix[p]) / 255
			im.Pix[p*3], im.Pix[p*3+1], im.Pix[p*3+2] = v, v, v
		}
	}
	return im
}
