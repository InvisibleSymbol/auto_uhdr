package basefix

import (
	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/xmath"
)

// Options controls highlight reconstruction. The zero value is deliberately inert —
// Enabled is false — so a caller that forgets to configure it gets the byte-for-byte
// passthrough the pipeline had before, not a half-configured repair. Start from
// [DefaultOptions].
type Options struct {
	// Enabled turns reconstruction on. False makes [Apply] return the caller's own
	// baseJPEG and sdrLinear untouched, at no cost, which is the whole opt-out.
	Enabled bool

	// Space is the colour space the base JPEG's pixels are encoded in, and the space
	// the output is encoded back into. The linear images [Apply] is given are in
	// [color.WorkingSpace] regardless. Pass what icc.IdentifyJPEG measured on the same
	// bytes; [color.Unknown] is rejected rather than silently assumed to be sRGB.
	Space color.Space

	// ClipCode is the 8-bit level at or above which a channel counts as clipped. 254
	// rather than 255 because the camera's own encode leaves a rim of 254s around a
	// blown region that is just as flat and just as recoverable.
	ClipCode int

	// Knee is the encoded level, in [0,1] (multiply by 255 for a code value), where the
	// highlight shoulder starts and where the reconstruction starts being blended in.
	// It is the single dial for the trade this package exists to make.
	//
	// Below Knee the output is bit-identical to the input: the shoulder is the identity
	// there and the blend weight is zero. From Knee to 255 the range is compressed to
	// make room for everything the camera clipped. Lowering it buys more recovered
	// detail and costs more contrast in the highlights that were never clipped; raising
	// it does the reverse, and at 1.0 the package can do nothing at all.
	//
	// One value serves as both the shoulder knee and the blend gate on purpose. If they
	// differed, the output at the lower of the two would jump by the difference between
	// the curve and the identity, which is exactly the hard boundary this is trying to
	// avoid.
	Knee float64

	// MaxLevelQuantile picks the reconstructed level that the shoulder maps to 1.0, as
	// a quantile of the levels actually present in the repaired region. Anything above
	// it re-clips. A quantile rather than the maximum because one hot pixel would
	// otherwise stretch the curve and spend the whole recovered range on nothing;
	// [Stats.ReclippedFrac] reports what the choice costs. Ignored when MaxLevel is set.
	MaxLevelQuantile float64

	// MaxLevel overrides the derived shoulder top with a fixed linear level (1.0 being
	// the old clipping point). 0 derives it from the image via MaxLevelQuantile. Set it
	// to hold a burst or a panorama to one curve.
	MaxLevel float64

	// HeadroomLo and HeadroomHi gate the repair on there being something to recover, as
	// encoded levels. Where the RAW is clipped too, the reconstruction has no structure
	// to offer and the shoulder would only darken the region for nothing; this closes
	// the blend there. The gate is evaluated on a smoothed low-resolution field, not
	// per pixel, so it varies far more slowly than the detail being recovered and cannot
	// make the output non-monotone in scene luminance.
	HeadroomLo, HeadroomHi float64

	// DesatLo and DesatHi blend recovered colour toward neutral over that range of
	// encoded reconstructed level. Real highlights desaturate as they approach a light
	// source, LibRaw's own highlight blending has already rescaled chroma above
	// RawLinearLimit, and a saturated recovered core reads as a coloured blob where the
	// camera showed white. Set both equal to disable.
	DesatLo, DesatHi float64

	// RatioScale is the downsampling factor for the local ratio field q, per dimension.
	// q must be low-frequency — it is a correction for the camera's tone rendering, not
	// a second copy of the image — and computing it at 1/RatioScale resolution enforces
	// that while making the push-pull hole fill cheap. Larger is smoother and blunter.
	RatioScale int

	// RatioBlur is the box-blur radius, in cells of the RatioScale grid, applied to q
	// after the holes are filled. It removes the blockiness the fill leaves at the
	// boundary between measured and extrapolated cells.
	RatioBlur int

	// RawLinearLimit is raw.Meta.LinearLimit: the normalised level up to which the RAW
	// develop is exactly linear. It is used for reporting only — see
	// [Stats.AboveRawLinearLimitFrac] and the package doc — and 0 means "not known",
	// which suppresses that statistic rather than guessing.
	RawLinearLimit float64

	// Quality is the JPEG quality for the re-encoded base, 1-100.
	Quality int
}

// DefaultOptions returns the settings the measurements in this package's tests were
// taken with. Enabled is false: turning this on is a decision about the output image
// that the caller has to make, not one a default should make for them.
func DefaultOptions() Options {
	return Options{
		Enabled:          false,
		Space:            color.SRGB,
		ClipCode:         254,
		Knee:             0.78,
		MaxLevelQuantile: 0.999,
		MaxLevel:         0,
		HeadroomLo:       1.0,
		HeadroomHi:       1.08,
		DesatLo:          1.10,
		DesatHi:          1.45,
		RatioScale:       8,
		RatioBlur:        3,
		Quality:          95,
	}
}

// normalize clamps the fields that would otherwise divide by zero, index out of range or
// invert a range, so that every downstream stage can assume sanity. It does not report:
// a knee of 2 is a caller mistake, but silently doing nothing is a better answer than
// failing a conversion over a tuning parameter.
func (o *Options) normalize() {
	if o.ClipCode < 1 {
		o.ClipCode = 254
	}
	o.ClipCode = min(o.ClipCode, 255)
	o.Knee = xmath.Clamp01(o.Knee)
	if o.MaxLevelQuantile <= 0 || o.MaxLevelQuantile > 1 {
		o.MaxLevelQuantile = 0.999
	}
	if o.MaxLevel < 0 {
		o.MaxLevel = 0
	}
	if o.HeadroomHi < o.HeadroomLo {
		o.HeadroomHi = o.HeadroomLo
	}
	if o.DesatHi < o.DesatLo {
		o.DesatHi = o.DesatLo
	}
	if o.RatioScale < 1 {
		o.RatioScale = 1
	}
	if o.RatioBlur < 0 {
		o.RatioBlur = 0
	}
	if o.Quality < 1 || o.Quality > 100 {
		o.Quality = 95
	}
}
