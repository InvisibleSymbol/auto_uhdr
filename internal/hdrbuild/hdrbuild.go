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
//     the image) and Strength (here genuinely stops of lift at the plateau).
//   - Strength 0 = pure recovery, with no display boost on top.
//
// # ModeDevelop
//
// The anchored RAW linear image is used directly as the HDR rendition (creative).
//
// In every mode a soft shoulder near the max-boost ceiling compresses instead of hard-clipping.
package hdrbuild

import (
	"errors"
	"math"
	"slices"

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
	// Strength scales the boost. Its unit depends on Mode: in ModeHighlight it is display boost in
	// STOPS at the plateau (default 1.5), while in ModeRawBoost it is a dimensionless MULTIPLIER on
	// the measured RAW/JPEG ratio (default 1.0). 0 is honoured in both — it means no boost — and
	// negative values are treated as 0 rather than being silently replaced by a default.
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
}

// DefaultOptions returns balanced defaults.
func DefaultOptions() Options {
	return Options{Mode: ModeHighlight, RecoverLo: 0.90, RecoverHi: 0.97,
		Threshold: 0.3, RampWidth: 0.35, Strength: 1.5, GuideRadiusFrac: 0, GuideEps: 1e-4,
		BlurFrac: 0, MaxBoostStops: 3.0}
}

// anchorGains returns per-channel multipliers k such that raw*k matches sdr in the midtones.
func anchorGains(sdr, raw *imaging.Image) [3]float64 {
	const loY, hiY = 0.12, 0.90
	W, H := sdr.W, sdr.H
	step := 1
	if W*H > 400000 {
		step = int(math.Sqrt(float64(W*H) / 400000.0))
	}
	var ratios [3][]float64
	for y := 0; y < H; y += step {
		for x := 0; x < W; x += step {
			i := (y*W + x) * 3
			ys := 0.2126*float64(sdr.Pix[i]) + 0.7152*float64(sdr.Pix[i+1]) + 0.0722*float64(sdr.Pix[i+2])
			if ys < loY || ys > hiY {
				continue
			}
			for c := range 3 {
				rv := float64(raw.Pix[i+c])
				sv := float64(sdr.Pix[i+c])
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
func Build(sdrLin, rawLin *imaging.Image, o Options) (*imaging.Image, [3]float64) {
	hdr, k, err := Compute(sdrLin, rawLin, o)
	if err != nil {
		panic(err)
	}
	return hdr, k
}

// Compute produces the HDR-linear image. sdrLin and rawLin must be the same dimensions
// (rawLin already lens-corrected and registered to the JPEG grid), both scene/display-linear;
// a mismatched pair returns [ErrDimMismatch].
//
// The check is not decorative. The two images share one pixel offset, so a mismatch either reads
// out of bounds — and it does so inside an [imaging.ParallelBands] worker, where the panic used to
// kill the process outright — or, when rawLin is the larger of the two, silently renders a
// misaligned frame with no error at all.
func Compute(sdrLin, rawLin *imaging.Image, o Options) (*imaging.Image, [3]float64, error) {
	if sdrLin.W != rawLin.W || sdrLin.H != rawLin.H {
		return nil, [3]float64{}, ErrDimMismatch
	}
	W, H := sdrLin.W, sdrLin.H
	k := anchorGains(sdrLin, rawLin)
	out := imaging.New(W, H)

	if o.Mode == ModeDevelop {
		for i := range W * H * 3 {
			v := float64(rawLin.Pix[i]) * k[i%3]
			out.Pix[i] = float32(softShoulder(v, o.MaxBoostStops))
		}
		return out, k, nil
	}

	if o.Mode == ModeRawBoost {
		// Gate from the JPEG, magnitude from the RAW. gate = smoothstep(threshold..) on JPEG
		// luma masks the shadows (no dark->bright glow, no raw shadow noise). Per channel,
		// rawGain = log2(raw·k / sdr) and out = sdr·2^(strength·gate·rawGain): bright surfaces
		// lift by how bright the RAW says they are, and in clipped regions the flat-white JPEG
		// makes this reconstruct the raw value — real detail, sharp, for free. Per-channel keeps
		// coloured (unclipped) highlights saturated; clipped-highlight colour is cleaned by the
		// gain map's highlight neutralization.
		//
		// Both ratios go through gainLog2, which is where a negative or non-finite RAW sample is
		// stopped: past this point a NaN is invisible to every min/max in the pipeline.
		//
		// The ramp top is deliberately NOT clamped to 1.0: clamping made Threshold >= 1.0 collapse
		// the smoothstep to a step and deliver FULL boost to pure white, the opposite of the dial's
		// meaning. Strength is used as given (negatives floored at 0) — coercing 0 to 1.0 made the
		// knob non-monotone at exactly the value documented as "no boost".
		rampHi := o.Threshold + o.RampWidth
		strength := math.Max(o.Strength, 0)
		chroma := xmath.Clamp01(o.ChromaStrength)
		imaging.ParallelRows(H, func(py0, py1 int) {
			for p := py0 * W; p < py1*W; p++ {
				i := p * 3
				lS := 0.2126*float64(sdrLin.Pix[i]) + 0.7152*float64(sdrLin.Pix[i+1]) + 0.0722*float64(sdrLin.Pix[i+2])
				// anchored RAW luminance; its ratio to the SDR luminance is the neutral gain.
				lR := 0.2126*float64(rawLin.Pix[i])*k[0] + 0.7152*float64(rawLin.Pix[i+1])*k[1] + 0.0722*float64(rawLin.Pix[i+2])*k[2]
				gate := xmath.Smoothstep(o.Threshold, rampHi, lS)
				rgLum := gainLog2(lR, lS, o.MaxBoostStops)
				// optionally ramp chroma with JPEG brightness so recovery concentrates in clipping.
				cEff := chroma
				if o.ChromaTrack {
					cEff *= xmath.Smoothstep(0.5, 1.0, lS)
				}
				for c := range 3 {
					s := float64(sdrLin.Pix[i+c])
					rv := float64(rawLin.Pix[i+c]) * k[c]
					rgC := gainLog2(rv, s, o.MaxBoostStops)
					rg := xmath.Lerp(rgLum, rgC, cEff) // neutral..per-channel
					rg = logBoostCurve(rg, o.MaxBoostStops, o.BoostCurve)
					// RAW recovery plus an optional neutral synthetic lift, both under the JPEG gate.
					e := (rg*strength + o.SynthLift) * gate
					out.Pix[i+c] = float32(softShoulder(s*math.Exp2(e), o.MaxBoostStops))
				}
			}
		})
		return out, k, nil
	}

	// SDR luma drives the recovery gate and boost ramp.
	luma := make([]float64, W*H)
	imaging.ParallelRows(H, func(py0, py1 int) {
		for p := py0 * W; p < py1*W; p++ {
			luma[p] = 0.2126*float64(sdrLin.Pix[p*3]) + 0.7152*float64(sdrLin.Pix[p*3+1]) + 0.0722*float64(sdrLin.Pix[p*3+2])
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
			rY := 0.2126*float64(rawLin.Pix[i])*k[0] + 0.7152*float64(rawLin.Pix[i+1])*k[1] + 0.0722*float64(rawLin.Pix[i+2])*k[2]
			g := gainLog2(rY, luma[p], o.MaxBoostStops)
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
	rampHi := o.Threshold + o.RampWidth
	strength := math.Max(o.Strength, 0)
	imaging.ParallelRows(H, func(py0, py1 int) {
		for p := py0 * W; p < py1*W; p++ {
			i := p * 3
			// display boost: monotonic fixed-width ramp from the threshold, plateauing at full
			// strength. Never decreases with luminance, so no gain valley (= no gray outline).
			yb := lumaBoost[p]
			liftW := xmath.Smoothstep(o.Threshold, rampHi, yb)
			boost := math.Exp2(strength * liftW)

			if gRec != nil {
				// guided luminance-gain path (expert knob)
				gain := math.Exp2(gRec[p]) * boost
				for c := range 3 {
					v := float64(sdrLin.Pix[i+c]) * gain
					out.Pix[i+c] = float32(softShoulder(v, o.MaxBoostStops))
				}
				continue
			}

			// Default: clip-gated per-channel splice. wRec is ~0 below the SDR clip point, so RAW
			// content only ever replaces clipped/near-clipped JPEG data.
			wRec := xmath.Smoothstep(o.RecoverLo, o.RecoverHi, luma[p])
			for c := range 3 {
				s := float64(sdrLin.Pix[i+c])
				rv := float64(rawLin.Pix[i+c]) * k[c]
				recovered := s*(1-wRec) + math.Max(s, rv)*wRec
				out.Pix[i+c] = float32(softShoulder(recovered*boost, o.MaxBoostStops))
			}
		}
	})
	return out, k, nil
}
