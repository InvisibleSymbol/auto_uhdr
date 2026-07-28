package arw2uhdr

import (
	"errors"
	"fmt"
	"math"
)

// ErrInvalidOptions is the sentinel every [Options.Validate] problem wraps, so a caller can
// test errors.Is(err, ErrInvalidOptions) on the joined result or on an error returned by
// [Converter.Convert].
var ErrInvalidOptions = errors.New("invalid options")

// The upper bounds that are not simply 1. Each is the first value the pipeline cannot
// represent or cannot act on, rather than a round number: a rejected value is one the code
// would otherwise have silently clamped, silently ignored, or turned into a degenerate
// result. They are exported so a front end can quote them in its own messages without
// deriving them a second time.
const (
	// MaxStops is the first boost, in stops, that a float32 HDR pixel cannot hold:
	// float32(math.Exp2(128)) measures as +Inf while 127.999 is finite. hdrbuild writes its
	// output as []float32, so 128 stops is unrepresentable whichever knob reached it.
	MaxStops = 128.0
	// MaxBoostCurve bounds [Options.BoostCurve]. The curve is log1p(b*t)/log1p(b); at b=1e6 a
	// gain 1% of the ceiling already maps to 67% of it, so the shape is a step well before
	// this, and past it the value only creeps toward its b->infinity limit.
	MaxBoostCurve = 1e6
	// MaxGainMapScale bounds [Options.GainMapScale]. Gain-map dimensions are (W+sf-1)/sf, so
	// at a 8000-pixel width sf=65536 already yields a 1x1 map; near math.MaxInt the W+sf-1
	// rounding overflows and yields a 0x0 one.
	MaxGainMapScale = 1 << 16
)

// Validate reports everything wrong with o at once, as an [errors.Join] of one error per
// problem, each wrapping [ErrInvalidOptions]. It returns nil when o is usable.
//
// It rejects three classes of value that the pipeline used to absorb in silence:
//
//   - NaN and infinities. Every comparison against NaN is false, so a NaN Threshold does not
//     trip a range clamp; it propagates into the gate and out through the gain map, which is
//     how a whole file could come back with hdrgm:GainMapMax="NaN".
//   - Out-of-range numerics. hdrbuild floors a negative Strength at 0, xmath.Clamp01 pulls
//     Chroma back into [0,1], gainmap raises a ScaleFactor below 1 to 1 — in each case the
//     conversion succeeds and reports success while doing something other than what was
//     asked.
//   - Enum values outside the defined constants. Every resolver in options.go ends in a
//     default: branch, so [HDRMode](99) rendered ModeHighlight and Demosaic(-1) decoded AHD.
//
// The zero [Options] is deliberately invalid — MaxBoost 0 and GainMapScale 0 are both
// rejected — because it is not a usable configuration: start from [DefaultOptions].
//
// [New] cannot return this error (its signature predates validation and callers pass its
// result straight into a struct field), so it records it and [Converter.Convert] returns it
// before touching any input. A caller that wants the error at construction time calls
// Validate directly; there is no second constructor for it.
func (o Options) Validate() error {
	var probs []error
	bad := func(format string, args ...any) {
		probs = append(probs, fmt.Errorf("%w: "+format, append([]any{ErrInvalidOptions}, args...)...))
	}

	// num checks one float field. lo/hi are inclusive unless the matching *Open is set.
	num := func(name string, v, lo, hi float64, loOpen, hiOpen bool) {
		span := fmt.Sprintf("%c%g, %g%c", map[bool]byte{true: '(', false: '['}[loOpen], lo, hi,
			map[bool]byte{true: ')', false: ']'}[hiOpen])
		switch {
		case math.IsNaN(v):
			bad("%s is NaN, want a number in %s", name, span)
		case math.IsInf(v, 0):
			bad("%s is %v, want a finite number in %s", name, v, span)
		case v < lo || (loOpen && v == lo) || v > hi || (hiOpen && v == hi):
			bad("%s = %v, out of range %s", name, v, span)
		}
	}

	// hdrbuild floors negatives with math.Max(Strength, 0), so a negative is silently 0. In
	// HDRHighlight the value reads as stops, hence the float32 ceiling.
	num("Strength", o.Strength, 0, MaxStops, false, true)
	// Compared against SDR luma, which linearizeSRGB puts in [0,1]. At or above 1.0 nothing is
	// boosted, which is the documented "off" and stays legal.
	num("Threshold", o.Threshold, 0, 1, false, false)
	// A span in that same luma domain. Negatives put the ramp top below Threshold, which
	// degenerates to exactly the RampWidth == 0 hard step, so they are a silent no-op.
	num("RampWidth", o.RampWidth, 0, 1, false, false)
	// 0 makes the soft shoulder pin every pixel to 2^0 = 1.0 while gainmap reads 0 as "derive
	// the cap from the data" — one value, two meanings. Negatives invert the clamp bounds.
	num("MaxBoost", o.MaxBoost, 0, MaxStops, true, true)
	// hdrbuild applies Clamp01, so anything outside [0,1] is silently clamped.
	num("Chroma", o.Chroma, 0, 1, false, false)
	// The curve is the identity for b <= 0, so a negative is silently "off".
	num("BoostCurve", o.BoostCurve, 0, MaxBoostCurve, false, false)
	// Stops added straight to the boost exponent. Negatives are discarded by the gain map's
	// MinLog2 = 0 floor, so they cannot darken but do nothing either.
	num("RawLift", o.RawLift, 0, MaxStops, false, true)

	if o.GainMapScale < 1 || o.GainMapScale > MaxGainMapScale {
		bad("GainMapScale = %d, out of range [1, %d]", o.GainMapScale, MaxGainMapScale)
	}
	// 0 is legal and means "the container package's own default"; [Options.encodeOptions]
	// only overrides ultrahdr's quality when the field is positive. image/jpeg would clip
	// anything else into [1,100] without saying so.
	if o.GainMapQuality < 0 || o.GainMapQuality > 100 {
		bad("GainMapQuality = %d, out of range [1, 100] (0 selects the default)", o.GainMapQuality)
	}

	if o.Mode < HDRRaw || o.Mode > HDRDevelop {
		bad("Mode = %d, not one of HDRRaw(%d), HDRHighlight(%d), HDRDevelop(%d)",
			int(o.Mode), int(HDRRaw), int(HDRHighlight), int(HDRDevelop))
	}
	if o.Lens < LensOff || o.Lens > LensDistortionCA {
		bad("Lens = %d, not one of LensOff(%d), LensDistortion(%d), LensDistortionCA(%d)",
			int(o.Lens), int(LensOff), int(LensDistortion), int(LensDistortionCA))
	}
	if o.GainMap < GainMapLuminance || o.GainMap > GainMapRGB {
		bad("GainMap = %d, not one of GainMapLuminance(%d), GainMapRGB(%d)",
			int(o.GainMap), int(GainMapLuminance), int(GainMapRGB))
	}
	if o.Demosaic < DemosaicAHD || o.Demosaic > DemosaicLinear {
		bad("Demosaic = %d, not one of DemosaicAHD(%d)..DemosaicLinear(%d)",
			int(o.Demosaic), int(DemosaicAHD), int(DemosaicLinear))
	}
	// SpaceAuto is the zero value and means "identify it from the file", so it is legal;
	// anything else has to name a space this package knows, or the base would be
	// linearized through a transfer function that does not exist.
	if o.SourceSpace != SpaceAuto && !o.SourceSpace.Valid() {
		bad("SourceSpace = %d, not one of %v (or SpaceAuto)", uint8(o.SourceSpace), Spaces())
	}

	// The estimator raises anything below 1 to its own default, so a negative is not an
	// error there — but it is a caller who meant something and did not get it.
	rt := o.RegisterTuning
	for _, f := range []struct {
		name string
		v    int
	}{
		{"RegisterTuning.WorkWidth", rt.WorkWidth}, {"RegisterTuning.Patch", rt.Patch},
		{"RegisterTuning.SearchRad", rt.SearchRad}, {"RegisterTuning.GridX", rt.GridX},
		{"RegisterTuning.GridY", rt.GridY},
	} {
		if f.v < 0 {
			bad("%s = %d, must be >= 0 (0 selects the default)", f.name, f.v)
		}
	}

	return errors.Join(probs...)
}
