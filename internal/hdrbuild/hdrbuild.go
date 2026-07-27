// Package hdrbuild constructs the HDR-linear rendition used to compute the gain map.
//
// Three modes are available; [ModeRawBoost] is what the CLI ships as its default.
//
// # ModeRawBoost
//
// Gate from the JPEG, magnitude from the RAW. The per-pixel boost is the measured log2 ratio of
// the (anchored) RAW to the JPEG, masked by a smoothstep on JPEG luma so shadows stay put. In
// clipped regions the flat-white JPEG makes this reconstruct the RAW value, so real detail comes
// back for free. Here Strength is a MULTIPLIER on that measured ratio, not a count of stops:
// Strength 0 means no boost at all, and 1.0 means "exactly what the RAW says".
//
// # ModeHighlight
//
// RAW content is spliced in ONLY where the SDR is clipped/near-clipped — that is where the JPEG
// has no valid data and any recovered detail is a win. Everywhere else the JPEG already has valid
// data, so the HDR is just the SDR times a tone-dependent display boost; no RAW blending there
// (blending RAW into bright but unclipped areas smears partial-clip mottling over clean JPEG
// content).
//
//   - Recovery gate: RecoverLo..RecoverHi sits at the SDR clip point (~0.90..0.985 luma).
//   - Display boost: dials Threshold (how far down the tonal range it reaches; lower = more of
//     the image) and HighlightStops (stops of lift at the plateau).
//   - Strength 0 = the SDR untouched: no display boost AND no recovery.
//
// # ModeDevelop
//
// The anchored RAW linear image is used directly as the HDR rendition (creative). Strength
// interpolates toward it in the log domain, so 0 is the SDR and 1 the anchored RAW.
//
// # Strength
//
// Strength means one thing in all three modes: a dimensionless multiplier on the total boost,
// measured in stops. 1.0 is "exactly what the mode says", 0 is the SDR untouched, 2.0 is twice
// the log-domain distance. Nothing in this package treats it as a count of stops; the stop-valued
// magnitudes live in their own fields ([Options.HighlightStops], [Options.SynthLift]).
//
// In every mode a soft shoulder near the max-boost ceiling compresses instead of hard-clipping.
package hdrbuild

import (
	"errors"
	"math"
	"slices"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/xmath"
)

// ErrDimMismatch is returned when the SDR and RAW images differ in size. The two
// are indexed with a single shared offset, so a mismatch is a caller error, not
// something to render around.
var ErrDimMismatch = errors.New("hdrbuild: sdr and raw dimensions differ")

// Mode selects the HDR-derivation strategy.
type Mode int

// The available HDR-derivation strategies; see the package doc for what each does.
const (
	ModeHighlight Mode = iota // JPEG-anchored highlight recovery + optional display boost (default)
	ModeDevelop               // full RAW linear as HDR (creative)
	ModeRawBoost              // JPEG-gated, RAW-luminance-driven boost (physical; recovers clipped detail for free)
)

// Options controls HDR construction.
type Options struct {
	Mode Mode

	// Recovery gate: RAW recovery ramps in over this SDR-luma range. This sits at the SDR clip
	// point so RAW content only ever replaces clipped/near-clipped JPEG data.
	RecoverLo float64 // default 0.90
	RecoverHi float64 // default 0.97

	// Display boost (the "dials"). The boost is MONOTONIC in SDR luma: it ramps from Threshold and
	// plateaus RampWidth above it — it never falls back toward the highlights. (An earlier "taper"
	// that zeroed the boost before the recovery zone created a gain valley around every bright
	// object, rendering as gray outlines. The ceiling is handled by the soft shoulder instead.)
	//
	// The ramp is FIXED-WIDTH so the threshold dial is responsive: lowering it slides the whole
	// ramp down and brings midtones to FULL strength (a threshold→white ramp would merely stretch,
	// giving midtones only a sliver of boost and making the dial look inert). The ramp top is NOT
	// clamped to 1.0: a Threshold at or above 1.0 therefore boosts nothing, which is what a caller
	// dialling the threshold up to disable the effect expects.
	Threshold float64 // SDR luma where the boost ramp begins; lower reaches more of the image (default 0.3)
	// RampWidth is the luma span over which the boost reaches full strength (default 0.35).
	// A value <= 0 is a hard step at Threshold, not an error and not silently defaulted.
	RampWidth float64
	// Strength is a dimensionless MULTIPLIER on the total boost, in every mode (default 1.0):
	// the HDR result is sdr·2^(Strength·stops), where stops is what the mode derived. 1.0 is
	// "exactly what the mode says", 0 is the SDR untouched, 2.0 doubles the log-domain distance.
	// 0 is honoured everywhere — it means no boost, including no highlight recovery — and negative
	// values are treated as 0 rather than being silently replaced by a default.
	//
	// It used to be stops of display boost in ModeHighlight and a multiplier in ModeRawBoost, so
	// Strength 0 meant "no boost" in one mode and "recovery only, up to 0.571 stops measured" in
	// the other. ModeHighlight's stops moved to HighlightStops; (Strength 1, HighlightStops 1.5)
	// is the old Strength 1.5.
	Strength float64

	// GuideRadiusFrac optionally smooths the recovery gain with an SDR-guided filter (fraction of
	// image width). Default 0 (off): with the clip-gated recovery it is unnecessary and it can
	// soften genuine recovered detail. Kept as an expert knob.
	GuideRadiusFrac float64
	// GuideEps is the guided-filter regularizer (used only if GuideRadiusFrac > 0).
	GuideEps float64

	// BlurFrac optionally low-passes the boost ramp's luma (fraction of width; default 0).
	BlurFrac float64

	// ChromaStrength (ModeRawBoost only) dials how much of the boost is per-channel vs neutral,
	// in [0,1]. Each channel's gain is lerp(luminanceGain, perChannelGain, ChromaStrength). At 0
	// the boost is a single neutral multiplier that keeps the JPEG's exact colour (no mid-highlight
	// desaturation, but no per-channel recovery either — and the RGB gain map degenerates to the
	// single-channel one). At 1 it is full per-channel recovery (rebuilds clipped colour, but pulls
	// mid-highlights toward the flatter RAW colour). Small values (~0.3) add some real colour
	// without a jarring transition.
	ChromaStrength float64
	// ChromaTrack (ModeRawBoost only) scales ChromaStrength by JPEG brightness, so per-channel
	// colour recovery ramps in with clipping: neutral (colour-preserving) in the midtones where the
	// JPEG's colour is good, rising to full ChromaStrength in the brightest/clipped highlights where
	// the JPEG lost colour. With this on, ChromaStrength is the PEAK reached at clipping.
	ChromaTrack bool

	// BoostCurve (ModeRawBoost only) reshapes the raw-derived gain from linear (0) toward
	// logarithmic (>0). The recovered gain, over its 0..MaxBoostStops range, is remapped by
	// log(1+b·t)/log(1+b), a concave curve that lifts partially-clipped mid-highlights up toward the
	// recovery ceiling while the top compresses. 0 = current linear recovery; larger = more lift.
	// Endpoints are fixed (no gain stays no gain; a fully-clipped pixel still reaches the ceiling).
	BoostCurve float64

	// SynthLift (ModeRawBoost only) layers a neutral, luma-driven synthetic boost on top of the
	// RAW recovery, in stops at the gate plateau. Unlike the recovery (which is zero wherever the
	// JPEG wasn't clipped), this lifts unclipped mid-highlights too — it rides the same JPEG-luma
	// gate, so Threshold still masks the shadows and lowering it reaches further down the range.
	// Default 0 (off). It is neutral (equal per channel), so it brightens without shifting colour.
	SynthLift float64

	MaxBoostStops float64 // ceiling on total boost, in stops (default 3.0)

	// HighlightStops is [ModeHighlight]'s display boost at the gate plateau, in stops, at
	// Strength 1. It carries the magnitude that Strength used to carry directly, which is
	// what lets Strength be the same dimensionless multiplier in every mode — and lets
	// Strength 0 mean "no boost" in ModeHighlight as it always has in ModeRawBoost.
	// Default 1.5, which is the number the old stops-valued Strength defaulted to.
	HighlightStops float64

	// Space names the RGB primaries the linear SDR and RAW inputs are expressed in. Every
	// luminance in this package — the gate's SDR luma, the anchored RAW luminance, the
	// anchor's own tone axis — is derived from its [color.Space.LumaWeights], instead of
	// the BT.709 triple that used to be written out five times here.
	//
	// The zero value ([color.Unknown]) means [color.WorkingSpace]: this package's contract
	// is already that both inputs arrive in the pipeline's working space, so "the caller
	// did not say" and "the caller said working space" are the same statement here, and
	// resolving it that way keeps the default bit-identical to the hardcoded weights.
	Space color.Space

	// RawLinearLimit is the normalized level up to which rawLin is exactly linear
	// (raw.Meta.LinearLimit; measured 0.430-0.489 on the Sony samples with LibRaw's
	// highlight-blend mode). Above it LibRaw's blend_highlights has rebuilt clipped
	// channels from the unclipped ones, so the sample is a chroma reconstruction sitting
	// well above true linear — a fiction to fit a linear ratio against. Samples above the
	// limit are therefore dropped from the anchor fit.
	//
	// 0 (the zero value) and anything non-finite or negative mean "not reported", which is
	// treated as 1.0 — every sample linear, i.e. exactly the pre-limit behaviour.
	RawLinearLimit float64
}

// DefaultOptions returns balanced defaults.
func DefaultOptions() Options {
	return Options{Mode: ModeHighlight, RecoverLo: 0.90, RecoverHi: 0.97,
		Threshold: 0.3, RampWidth: 0.35, Strength: 1.0, HighlightStops: 1.5,
		GuideRadiusFrac: 0, GuideEps: 1e-4,
		BlurFrac: 0, MaxBoostStops: 3.0, Space: color.WorkingSpace, RawLinearLimit: 1.0}
}

// lumaWeights resolves [Options.Space] to its relative-luminance coefficients, falling
// back to the pipeline working space for the zero value and for a Space read from a
// config file that does not name anything this build knows.
func (o Options) lumaWeights() [3]float64 {
	if !o.Space.Valid() {
		return color.WorkingSpace.LumaWeights()
	}
	return o.Space.LumaWeights()
}

// rawLinearLimit resolves [Options.RawLinearLimit], mapping "not reported" and any
// out-of-domain value to 1.0 (treat the whole RAW as linear).
func (o Options) rawLinearLimit() float64 {
	v := o.RawLinearLimit
	if !(v > 0) || v > 1 || math.IsNaN(v) {
		return 1
	}
	return v
}

// strength resolves [Options.Strength] to the multiplier the modes apply. Negative is
// floored at 0 rather than being replaced by a default: 0 is a documented value.
func (o Options) strength() float64 { return math.Max(o.Strength, 0) }

// highlightStops resolves [Options.HighlightStops], mapping a non-finite or negative
// value to 0 (no display boost) rather than to a default.
func (o Options) highlightStops() float64 {
	if math.IsNaN(o.HighlightStops) || o.HighlightStops < 0 {
		return 0
	}
	return o.HighlightStops
}

// maxStops resolves [Options.MaxBoostStops]. NaN and negatives become 0 — a ceiling of
// "no boost" — rather than being passed on to xmath.Clamp with lo > hi.
func (o Options) maxStops() float64 {
	if math.IsNaN(o.MaxBoostStops) || o.MaxBoostStops < 0 {
		return 0
	}
	return o.MaxBoostStops
}

// Stats reports what a build measured about the scene, so a caller can tell a ceiling
// that bound from one that could not have.
//
// [Options.MaxBoostStops] is a limiter, and a limiter above what the scene can deliver
// is silently inert: measured on the seven Sony samples at the shipped settings, the
// boost tops out at 0.22-1.61 stops, so every ceiling from there to the 3.0 default
// produces byte-identical output. Nothing in the pipeline used to say so — the number
// looked like a target that was not being hit. MaxBoost and ClampedFrac say so exactly.
type Stats struct {
	// Anchor is the fitted anchor at [anchorRefLuma]; it is what [Compute] returns.
	Anchor [3]float64
	// AnchorAtWhite is the fitted anchor where the JPEG clips — the tone at which the
	// whole recovery happens, and the one the old scalar anchor was furthest from.
	AnchorAtWhite [3]float64
	// MaxBoost is the largest boost actually applied, in stops. When ClampedFrac is 0
	// this is also the scene's structural ceiling under these Options: no
	// MaxBoostStops above it can change the output.
	MaxBoost float64
	// MeanBoost is the mean applied boost over every pixel, in stops.
	MeanBoost float64
	// ClampedFrac is the fraction of pixels whose requested boost the MaxBoostStops
	// ceiling actually cut. 0 means the ceiling was inert.
	ClampedFrac float64
}

// --- the anchor --------------------------------------------------------------------
//
// The anchor turns RAW magnitudes into JPEG-relative gains, so whatever it gets wrong
// lands directly on the boost. It used to be one per-channel median of sdr/raw taken
// over luma 0.12..0.90, and a scalar cannot represent that relationship, because the
// relationship is a curve: measured over the seven Sony samples the median sdrY/rawY
// runs 0.83 -> 3.95 -> 2.41 across DSC01220's tone range, and on DSC01885 the per-
// channel R/G ratio runs 0.96 -> 1.67 -> 0.70. The scalar splits the difference, so its
// residual grows toward the highlights — and grows by a DIFFERENT amount per channel
// (DSC01885, 8-bit luma 224-239: R +0.68 st, G -0.10 st, B +0.65 st), which renders as a
// colour cast on exactly the highlights the mode exists to recover.
//
// So the anchor is fit as a function of tone instead: per-channel binned medians of
// log2(sdr/raw), smoothed, evaluated per pixel. Two things the fit must refuse to
// swallow:
//
//   - Clipped SDR. Where a JPEG channel sits at its clip point, sdr/raw measures the
//     clip, not the tone curve, and the measurement gets worse the closer to clipping
//     the bin is — i.e. exactly where the anchor matters most. Any pixel with a channel
//     at or above [anchorClipLin] is dropped whole (dropping only the offending channel
//     would bias the surviving ones toward that pixel's colour).
//   - RAW above [Options.RawLinearLimit]. There LibRaw's blend_highlights has rebuilt
//     clipped channels out of the unclipped ones; the value is a chroma reconstruction
//     sitting +0.31..+0.77 st above true linear, which is not a linear ratio at all.
//
// Both filters bite hardest at the top of the range, so the top populated bin sits below
// the clip point and everything above it is EXTRAPOLATED. The extrapolation is flat
// (hold the topmost fitted knot), which is the conservative choice: the alternative,
// continuing the fitted slope, compounds fit noise from the sparsest bin into the region
// that carries the entire boost.
//
// The fit is deliberately not constrained to be monotone in tone. The measured ratio is
// not monotone (0.83 -> 3.95 -> 2.41 rises then falls, because the JPEG's tone curve
// lifts the midtones and rolls off the highlights), so a monotone fit would have to
// misrepresent one end or the other.

const (
	// anchorBins is the number of tone knots the ratio is fit at.
	anchorBins = 24
	// anchorLUT is the size of the evaluation table built from those knots. The table
	// exists so the per-pixel path is a lookup and a lerp rather than three exp2 calls:
	// this runs over every sample of a 20 MP image.
	anchorLUT = 1024
	// anchorSamples is the target subsample size for the fit. The old scalar used 400k;
	// a curve needs its samples spread over anchorBins bins, and the highlight bins are
	// the sparse ones (0.4% of pixels on DSC01885) and the ones that matter.
	anchorSamples = 1 << 20
	// anchorClipLin is the linear SDR level at or above which a channel is treated as
	// clipped. 0.95 linear is 8-bit sRGB code 250.
	anchorClipLin = 0.95
	// anchorEps floors both sides of the ratio.
	anchorEps = 1e-4
	// anchorSmoothPasses is how many [1,2,1] passes run over the fitted knots.
	anchorSmoothPasses = 2
	// anchorMinCount is the sample count a bin needs before its median is trusted.
	anchorMinCount = 200
	// anchorRefLuma is the tone [Compute] reports the anchor at, for callers that want
	// one comparable number out of a curve. 0.5 linear is where the shipped gate opens.
	anchorRefLuma = 0.5
	// anchorGlobalLo/Hi is the luma window the fallback scalar median is taken over — the
	// old anchorGains window, kept verbatim so the fallback is the old behaviour exactly.
	anchorGlobalLo, anchorGlobalHi = 0.12, 0.90
)

// toneAxis maps a linear luma onto the anchor's fit axis.
//
// A square root, not the sRGB OETF: it is monotone, spreads a photographic tone range
// over the bins about as evenly (the OETF is close to a 1/2.2 power over most of its
// range), and costs one hardware instruction where the OETF costs a pow() — per sample,
// on a 20 MP image, twice.
func toneAxis(luma float64) float64 {
	if !(luma > 0) { // false for NaN as well as for <= 0
		return 0
	}
	if luma >= 1 {
		return 1
	}
	return math.Sqrt(luma)
}

// toneAnchor is the fitted anchor, resolved to a table over [toneAxis].
type toneAnchor struct {
	lut [anchorLUT][3]float64
}

// at returns the per-channel anchor gains at an SDR luma.
func (a *toneAnchor) at(luma float64) [3]float64 {
	x := toneAxis(luma) * (anchorLUT - 1)
	i := int(x)
	if i >= anchorLUT-1 {
		return a.lut[anchorLUT-1]
	}
	f := x - float64(i)
	lo, hi := &a.lut[i], &a.lut[i+1]
	return [3]float64{
		lo[0] + (hi[0]-lo[0])*f,
		lo[1] + (hi[1]-lo[1])*f,
		lo[2] + (hi[2]-lo[2])*f,
	}
}

// flatAnchor returns an anchor that is k at every tone — the shape the old scalar had.
func flatAnchor(k [3]float64) *toneAnchor {
	a := new(toneAnchor)
	for i := range a.lut {
		a.lut[i] = k
	}
	return a
}

// fitAnchor estimates sdr/raw per channel as a function of SDR luma.
func fitAnchor(sdr, raw *imaging.Image, o Options) *toneAnchor {
	w := o.lumaWeights()
	lim := o.rawLinearLimit()
	W, H := sdr.W, sdr.H
	step := 1
	if n := W * H; n > anchorSamples {
		step = int(math.Sqrt(float64(n) / anchorSamples))
	}
	var bins [anchorBins][3][]float64
	var global [3][]float64
	total := 0
	for y := 0; y < H; y += step {
		for x := 0; x < W; x += step {
			i := (y*W + x) * 3
			s0, s1, s2 := float64(sdr.Pix[i]), float64(sdr.Pix[i+1]), float64(sdr.Pix[i+2])
			if s0 >= anchorClipLin || s1 >= anchorClipLin || s2 >= anchorClipLin {
				continue
			}
			r0, r1, r2 := float64(raw.Pix[i]), float64(raw.Pix[i+1]), float64(raw.Pix[i+2])
			if r0 > lim || r1 > lim || r2 > lim {
				continue
			}
			ys := w[0]*s0 + w[1]*s1 + w[2]*s2
			b := int(toneAxis(ys) * anchorBins)
			if b >= anchorBins {
				b = anchorBins - 1
			}
			total++
			inGlobal := ys >= anchorGlobalLo && ys <= anchorGlobalHi
			for c := range 3 {
				sv, rv := float64(sdr.Pix[i+c]), float64(raw.Pix[i+c])
				if sv <= anchorEps || rv <= anchorEps {
					continue
				}
				v := math.Log2(sv / rv)
				bins[b][c] = append(bins[b][c], v)
				if inGlobal {
					global[c] = append(global[c], v)
				}
			}
		}
	}

	// A bin is trusted once it holds enough samples in every channel. The threshold
	// scales down for small images so a 64x64 unit-test frame still gets a real fit
	// instead of silently falling back.
	minCount := max(16, min(anchorMinCount, total/(4*anchorBins)))
	var knot [anchorBins][3]float64
	var have [anchorBins]bool
	for b := range anchorBins {
		if len(bins[b][0]) < minCount || len(bins[b][1]) < minCount || len(bins[b][2]) < minCount {
			continue
		}
		have[b] = true
		for c := range 3 {
			knot[b][c] = median(bins[b][c])
		}
	}

	lo, hi := -1, -1
	for b := range anchorBins {
		if have[b] {
			if lo < 0 {
				lo = b
			}
			hi = b
		}
	}
	if lo < 0 {
		// Nothing survived the filters: fall back to the old scalar median, and to unity
		// if even that has no samples. Degrading to the previous behaviour beats inventing
		// a curve out of noise.
		var k [3]float64
		for c := range 3 {
			if len(global[c]) == 0 {
				k[c] = 1
				continue
			}
			k[c] = math.Exp2(median(global[c]))
		}
		return flatAnchor(k)
	}

	// Interior gaps are bridged linearly in the log domain; the ends are held flat.
	for b := lo + 1; b < hi; b++ {
		if have[b] {
			continue
		}
		prev := b - 1
		next := b + 1
		for next <= hi && !have[next] {
			next++
		}
		f := float64(b-prev) / float64(next-prev)
		for c := range 3 {
			knot[b][c] = xmath.Lerp(knot[prev][c], knot[next][c], f)
		}
		have[b] = true
	}
	smoothKnots(&knot, lo, hi)

	a := new(toneAnchor)
	for i := range a.lut {
		// Knot b is centred at tone-axis position (b+0.5)/anchorBins; clamping u to
		// [lo, hi] is the flat extrapolation at both ends.
		u := float64(i)/(anchorLUT-1)*anchorBins - 0.5
		u = xmath.Clamp(u, float64(lo), float64(hi))
		j := int(math.Floor(u))
		if j >= hi {
			j = hi - 1
		}
		if j < lo {
			j = lo
		}
		f := u - float64(j)
		if hi == lo {
			f = 0
			j = lo
		}
		for c := range 3 {
			v := knot[j][c]
			if hi > lo {
				v = xmath.Lerp(knot[j][c], knot[j+1][c], f)
			}
			a.lut[i][c] = math.Exp2(v)
		}
	}
	return a
}

// smoothKnots runs [anchorSmoothPasses] passes of a [1,2,1] kernel over knot[lo..hi],
// clamping at the ends. Bin medians are robust but still noisy where a bin is thin, and
// a kink in the anchor is a kink in the rendered tone curve.
func smoothKnots(knot *[anchorBins][3]float64, lo, hi int) {
	if hi <= lo {
		return
	}
	var tmp [anchorBins][3]float64
	for range anchorSmoothPasses {
		for b := lo; b <= hi; b++ {
			p, n := max(b-1, lo), min(b+1, hi)
			for c := range 3 {
				tmp[b][c] = 0.25*knot[p][c] + 0.5*knot[b][c] + 0.25*knot[n][c]
			}
		}
		for b := lo; b <= hi; b++ {
			knot[b] = tmp[b]
		}
	}
}

// median sorts v in place and returns its middle element. v must be non-empty.
func median(v []float64) float64 {
	slices.Sort(v)
	return v[len(v)/2]
}

// logEps keeps the log2 ratios away from the singularity at 0.
const logEps = 1e-4

// gainLog2 is the one place a boost is measured, and therefore the one place a bad sample can
// enter the pipeline. It returns log2((num+logEps)/(den+logEps)) clamped to [0, maxStops], with
// anything non-positive or non-finite mapped to 0.
//
// The guard has to live HERE rather than downstream: a single RAW sample below -logEps makes the
// numerator negative and math.Log2 return NaN, and Go's builtin min/max propagate NaN, so neither
// xmath.Clamp nor gainmap's own max-tracking can filter it back out. Measured before this guard:
// one negative pixel in a 64x64 frame drove the gain map's MaxLog2 to NaN and left 0 of 4096
// encoded bytes non-zero — a structurally valid Ultra HDR file with no HDR in it.
func gainLog2(num, den, maxStops float64) float64 {
	n, d := num+logEps, den+logEps
	if !(n > 0) || !(d > 0) { // false for NaN as well as for <= 0
		return 0
	}
	g := math.Log2(n / d)
	if math.IsNaN(g) { // e.g. +Inf/+Inf
		return 0
	}
	return xmath.Clamp(g, 0, maxStops)
}

// softShoulder maps v through a smooth compressive shoulder that asymptotes to vmax (in the log2
// domain), so values near the ceiling compress rather than hard-clip — highlight detail survives.
//
// Every output pixel passes through here, so it doubles as the pipeline's last NaN gate: the
// guard is written !(v > 0) rather than v <= 0 precisely because the latter is false for NaN and
// would let one poisoned sample through to the gain map.
func softShoulder(v, maxStops float64) float64 {
	if !(v > 0) { // false for NaN as well as for <= 0
		return 0
	}
	lv := math.Log2(v)
	knee := maxStops - 0.7
	if lv <= knee {
		return v
	}
	span := maxStops - knee
	lp := knee + span*math.Tanh((lv-knee)/span)
	return math.Exp2(lp)
}

// logBoostCurve remaps a recovery gain g (in stops, 0..maxStops) from linear toward logarithmic as
// b rises: with t = g/maxStops, it returns maxStops·log(1+b·t)/log(1+b). b ≤ 0 is the identity. The
// curve is concave, so mid-level gains are lifted toward the ceiling (partially-clipped highlights
// pushed up), while the endpoints are fixed (0→0, maxStops→maxStops).
func logBoostCurve(g, maxStops, b float64) float64 {
	if b <= 0 || maxStops <= 0 {
		return g
	}
	t := xmath.Clamp01(g / maxStops)
	return maxStops * math.Log1p(b*t) / math.Log1p(b)
}

// guidedFilter runs a standard (box-window) guided filter of p with guide g. Output structure
// follows the guide: where the guide is flat, p collapses to its window mean. (He et al. name
// the guide I and the moments mean_I / corr_Ip; those are spelled out here because Go reserves
// leading capitals for exported identifiers.)
func guidedFilter(g, p []float64, w, h, r int, eps float64) []float64 {
	if r < 1 {
		out := make([]float64, len(p))
		copy(out, p)
		return out
	}
	box := func(v []float64) []float64 { return imaging.BoxBlurF(v, w, h, r, 1) }
	n := len(p)
	gp := make([]float64, n)
	gg := make([]float64, n)
	for i := range n {
		gp[i] = g[i] * p[i]
		gg[i] = g[i] * g[i]
	}
	meanG := box(g)
	meanP := box(p)
	corrGP := box(gp)
	corrGG := box(gg)
	a := make([]float64, n)
	b := make([]float64, n)
	for i := range n {
		va := (corrGP[i] - meanG[i]*meanP[i]) / (corrGG[i] - meanG[i]*meanG[i] + eps)
		a[i] = va
		b[i] = meanP[i] - va*meanG[i]
	}
	meanA := box(a)
	meanB := box(b)
	out := make([]float64, n)
	for i := range n {
		out[i] = meanA[i]*g[i] + meanB[i]
	}
	return out
}

// Build produces the HDR-linear image, panicking on input [Compute] rejects.
//
// It is the historical signature and is kept for callers that construct both images themselves
// and cannot get the dimensions wrong. Anything taking images from elsewhere — in particular a
// library caller supplying its own renderer inputs — should call [Compute] and handle the error.
//
// The returned triple is the anchor sampled at [anchorRefLuma]; see [Compute].
func Build(sdrLin, rawLin *imaging.Image, o Options) (*imaging.Image, [3]float64) {
	hdr, k, err := Compute(sdrLin, rawLin, o)
	if err != nil {
		panic(err)
	}
	return hdr, k
}

// Compute produces the HDR-linear image. It is [ComputeWithStats] without the stats.
//
// The returned triple is the fitted anchor evaluated at [anchorRefLuma]. The anchor is a curve
// now (see the anchor block above), so no single triple describes it; this one is reported
// because every caller of the old scalar wanted "the anchor around the middle of the range",
// and mid-grey is where the shipped gate opens.
func Compute(sdrLin, rawLin *imaging.Image, o Options) (*imaging.Image, [3]float64, error) {
	out, st, err := ComputeWithStats(sdrLin, rawLin, o)
	return out, st.Anchor, err
}

// ComputeWithStats produces the HDR-linear image and reports what it measured.
// sdrLin and rawLin must be the same dimensions (rawLin already lens-corrected and registered
// to the JPEG grid), both scene/display-linear; a mismatched pair returns [ErrDimMismatch].
//
// The check is not decorative. The two images share one pixel offset, so a mismatch either reads
// out of bounds — and it does so inside an [imaging.ParallelRows] worker, where the panic used to
// kill the process outright — or, when rawLin is the larger of the two, silently renders a
// misaligned frame with no error at all.
//
// [Options.MaxBoostStops] limits the TOTAL applied boost here, which is what its name says and
// what the old code did not do: it used to clamp only the RAW-derived component in ModeRawBoost
// and nothing at all in the other two modes, so Strength and SynthLift could push the result past
// the stated ceiling. Now Strength·(gain + lift) is what gets clamped, and [Stats.ClampedFrac]
// reports how often.
func ComputeWithStats(sdrLin, rawLin *imaging.Image, o Options) (*imaging.Image, Stats, error) {
	if sdrLin.W != rawLin.W || sdrLin.H != rawLin.H {
		return nil, Stats{}, ErrDimMismatch
	}
	W, H := sdrLin.W, sdrLin.H
	w := o.lumaWeights()
	a := fitAnchor(sdrLin, rawLin, o)
	strength := o.strength()
	maxStops := o.maxStops()
	out := imaging.New(W, H)
	acc := newBoostAcc(H)
	st := Stats{Anchor: a.at(anchorRefLuma), AnchorAtWhite: a.at(1)}

	switch o.Mode {
	case ModeDevelop:
		imaging.ParallelRows(H, func(py0, py1 int) {
			var mx, sm float64
			var cl int64
			for p := py0 * W; p < py1*W; p++ {
				i := p * 3
				lS := w[0]*float64(sdrLin.Pix[i]) + w[1]*float64(sdrLin.Pix[i+1]) + w[2]*float64(sdrLin.Pix[i+2])
				ka := a.at(lS)
				pe, clamped := 0.0, false
				for c := range 3 {
					s := float64(sdrLin.Pix[i+c])
					v := float64(rawLin.Pix[i+c]) * ka[c]
					// Strength means the same dimensionless thing here as in the other two
					// modes: it multiplies the log2 distance from the SDR. 1 is the anchored
					// RAW (what this mode has always produced, reproduced bit-exactly by the
					// fast path below) and 0 is the SDR untouched, so "0 = no boost" holds in
					// every mode.
					e := 0.0
					n, d := v+logEps, s+logEps
					ok := n > 0 && d > 0
					switch {
					case strength == 0 || !ok:
						v = s
					case strength == 1:
						e = math.Log2(n / d)
					default:
						e = strength * math.Log2(n/d)
						v = s * math.Exp2(e)
					}
					if e > maxStops {
						e, clamped = maxStops, true
						v = s * math.Exp2(e)
					}
					out.Pix[i+c] = float32(softShoulder(v, maxStops))
					if e > pe {
						pe = e
					}
				}
				mx, sm = math.Max(mx, pe), sm+pe
				if clamped {
					cl++
				}
			}
			acc.put(py0, mx, sm, cl)
		})

	case ModeRawBoost:
		// Gate from the JPEG, magnitude from the RAW. gate = smoothstep(threshold..) on JPEG
		// luma masks the shadows (no dark->bright glow, no raw shadow noise). Per channel,
		// rawGain = log2(raw·anchor / sdr) and out = sdr·2^(strength·gate·rawGain): bright
		// surfaces lift by how bright the RAW says they are, and in clipped regions the flat-white
		// JPEG makes this reconstruct the raw value — real detail, sharp, for free. Per-channel
		// keeps coloured (unclipped) highlights saturated; clipped-highlight colour is cleaned by
		// the gain map's highlight neutralization.
		//
		// Both ratios go through gainLog2, which is where a negative or non-finite RAW sample is
		// stopped: past this point a NaN is invisible to every min/max in the pipeline.
		//
		// The ramp top is deliberately NOT clamped to 1.0: clamping made Threshold >= 1.0 collapse
		// the smoothstep to a step and deliver FULL boost to pure white, the opposite of the dial's
		// meaning. Strength is used as given (negatives floored at 0) — coercing 0 to 1.0 made the
		// knob non-monotone at exactly the value documented as "no boost".
		rampHi := o.Threshold + o.RampWidth
		chroma := xmath.Clamp01(o.ChromaStrength)
		imaging.ParallelRows(H, func(py0, py1 int) {
			var mx, sm float64
			var cl int64
			for p := py0 * W; p < py1*W; p++ {
				i := p * 3
				lS := w[0]*float64(sdrLin.Pix[i]) + w[1]*float64(sdrLin.Pix[i+1]) + w[2]*float64(sdrLin.Pix[i+2])
				ka := a.at(lS)
				// anchored RAW luminance; its ratio to the SDR luminance is the neutral gain.
				lR := w[0]*float64(rawLin.Pix[i])*ka[0] + w[1]*float64(rawLin.Pix[i+1])*ka[1] + w[2]*float64(rawLin.Pix[i+2])*ka[2]
				gate := xmath.Smoothstep(o.Threshold, rampHi, lS)
				rgLum := gainLog2(lR, lS, maxStops)
				// optionally ramp chroma with JPEG brightness so recovery concentrates in clipping.
				cEff := chroma
				if o.ChromaTrack {
					cEff *= xmath.Smoothstep(0.5, 1.0, lS)
				}
				pe, clamped := 0.0, false
				for c := range 3 {
					s := float64(sdrLin.Pix[i+c])
					rv := float64(rawLin.Pix[i+c]) * ka[c]
					rgC := gainLog2(rv, s, maxStops)
					rg := xmath.Lerp(rgLum, rgC, cEff) // neutral..per-channel
					rg = logBoostCurve(rg, maxStops, o.BoostCurve)
					// RAW recovery plus an optional neutral synthetic lift, both under the JPEG gate.
					e := (rg*strength + o.SynthLift) * gate
					if e > maxStops {
						e, clamped = maxStops, true
					}
					out.Pix[i+c] = float32(softShoulder(s*math.Exp2(e), maxStops))
					if e > pe {
						pe = e
					}
				}
				mx, sm = math.Max(mx, pe), sm+pe
				if clamped {
					cl++
				}
			}
			acc.put(py0, mx, sm, cl)
		})

	default:
		// SDR luma drives the recovery gate and boost ramp.
		luma := make([]float64, W*H)
		imaging.ParallelRows(H, func(py0, py1 int) {
			for p := py0 * W; p < py1*W; p++ {
				luma[p] = w[0]*float64(sdrLin.Pix[p*3]) + w[1]*float64(sdrLin.Pix[p*3+1]) + w[2]*float64(sdrLin.Pix[p*3+2])
			}
		})
		lumaBoost := luma
		if o.BlurFrac > 0 {
			lumaBoost = imaging.BoxBlurF(luma, W, H, int(o.BlurFrac*float64(W)+0.5), 3)
		}

		// Optional expert knob: SDR-guided smoothing of a luminance-only recovery gain.
		// Default path (GuideRadiusFrac == 0) is the direct per-channel splice below.
		var gRec []float64
		if o.GuideRadiusFrac > 0 {
			gRec = make([]float64, W*H)
			for p := range W * H {
				i := p * 3
				ka := a.at(luma[p])
				rY := w[0]*float64(rawLin.Pix[i])*ka[0] + w[1]*float64(rawLin.Pix[i+1])*ka[1] + w[2]*float64(rawLin.Pix[i+2])*ka[2]
				g := gainLog2(rY, luma[p], maxStops)
				gRec[p] = g * xmath.Smoothstep(o.RecoverLo, o.RecoverHi, luma[p])
			}
			r := int(o.GuideRadiusFrac*float64(W) + 0.5)
			ge := o.GuideEps
			if ge <= 0 {
				ge = 1e-4
			}
			gRec = guidedFilter(luma, gRec, W, H, r, ge)
		}

		// As in ModeRawBoost: fixed-width ramp, top not clamped to 1.0, Strength honoured as given.
		//
		// Strength multiplies the TOTAL log2 boost — recovery included — rather than only the
		// display lift. That is what makes the knob mean the same thing it means in ModeRawBoost.
		// Measured before this change, on all seven Sony samples at Strength 0: ModeRawBoost gave
		// 0.000 stops everywhere while ModeHighlight still gave up to 0.571, because the recovery
		// splice ran unconditionally and only the display boost was scaled. The magnitude the old
		// stops-valued Strength carried now lives in [Options.HighlightStops], so the pair
		// (Strength 1, HighlightStops 1.5) reproduces the old Strength 1.5 exactly.
		rampHi := o.Threshold + o.RampWidth
		hlStops := o.highlightStops()
		imaging.ParallelRows(H, func(py0, py1 int) {
			var mx, sm float64
			var cl int64
			for p := py0 * W; p < py1*W; p++ {
				i := p * 3
				// display boost: monotonic fixed-width ramp from the threshold, plateauing at full
				// strength. Never decreases with luminance, so no gain valley (= no gray outline).
				liftW := xmath.Smoothstep(o.Threshold, rampHi, lumaBoost[p])
				lift := hlStops * liftW
				pe, clamped := 0.0, false

				if gRec != nil {
					// guided luminance-gain path (expert knob)
					e := strength * (gRec[p] + lift)
					if e > maxStops {
						e, clamped = maxStops, true
					}
					gain := math.Exp2(e)
					for c := range 3 {
						out.Pix[i+c] = float32(softShoulder(float64(sdrLin.Pix[i+c])*gain, maxStops))
					}
					pe = math.Max(e, 0)
				} else {
					// Default: clip-gated per-channel splice. wRec is ~0 below the SDR clip point,
					// so RAW content only ever replaces clipped/near-clipped JPEG data.
					wRec := xmath.Smoothstep(o.RecoverLo, o.RecoverHi, luma[p])
					ka := a.at(luma[p])
					for c := range 3 {
						s := float64(sdrLin.Pix[i+c])
						rv := float64(rawLin.Pix[i+c]) * ka[c]
						recovered := s*(1-wRec) + math.Max(s, rv)*wRec
						e := strength * (gainLog2(recovered, s, maxStops) + lift)
						if e > maxStops {
							e, clamped = maxStops, true
						}
						out.Pix[i+c] = float32(softShoulder(s*math.Exp2(e), maxStops))
						if e > pe {
							pe = e
						}
					}
				}
				mx, sm = math.Max(mx, pe), sm+pe
				if clamped {
					cl++
				}
			}
			acc.put(py0, mx, sm, cl)
		})
	}

	st.MaxBoost, st.MeanBoost, st.ClampedFrac = acc.reduce(W * H)
	return out, st, nil
}

// boostAcc accumulates applied-boost statistics one parallel band at a time. Each band
// writes exactly once, at index py0, which is unique to it — so the parallel render needs
// no atomics and the reduction is deterministic regardless of how the bands are scheduled.
type boostAcc struct {
	mx    []float64
	sum   []float64
	clamp []int64
}

func newBoostAcc(h int) *boostAcc {
	return &boostAcc{mx: make([]float64, h), sum: make([]float64, h), clamp: make([]int64, h)}
}

func (b *boostAcc) put(row int, mx, sum float64, clamped int64) {
	if row < 0 || row >= len(b.mx) {
		return
	}
	b.mx[row], b.sum[row], b.clamp[row] = mx, sum, clamped
}

// reduce folds the per-band accumulators over n pixels. MaxBoost is floored at 0: a mode
// that darkens a pixel reports no boost rather than a negative one.
func (b *boostAcc) reduce(n int) (maxB, meanB, clampedFrac float64) {
	var sum float64
	var cl int64
	for i := range b.mx {
		if b.mx[i] > maxB {
			maxB = b.mx[i]
		}
		sum += b.sum[i]
		cl += b.clamp[i]
	}
	if n > 0 {
		meanB, clampedFrac = sum/float64(n), float64(cl)/float64(n)
	}
	return maxB, meanB, clampedFrac
}
