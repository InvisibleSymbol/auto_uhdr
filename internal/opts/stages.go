package opts

import (
	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/basefix"
	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/hdrbuild"
	"github.com/invis/arw2uhdr/internal/icc"
	"github.com/invis/arw2uhdr/internal/raw"
	"github.com/invis/arw2uhdr/internal/register"
	"github.com/invis/arw2uhdr/internal/sonylens"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// The resolvers below mirror the unexported methods on [arw2uhdr.Options], one for one. They
// exist because a command outside the root package cannot call those methods, and a tool that
// hand-rolls the mapping instead renders a pipeline the product does not ship: four tools were
// still passing hdrbuild.DefaultOptions() (= ModeHighlight) long after the shipped default
// became ModeRawBoost, and one carried a verbatim copy of Demosaic.libraw.
//
// equiv_test.go runs the library's own stage constructors against these functions on real
// data, so the mirror is checked by execution rather than by review.

// Raw mirrors arw2uhdr.Options.rawOpts. Callers wanting a faster preview set HalfSize on the
// result; everything else — including the vendor inset crop, which aligns the decode with the
// area the camera JPEG covers — comes from raw.DefaultOpts and stays in step with it.
func Raw(o arw2uhdr.Options) raw.Opts {
	ro := raw.DefaultOpts()
	ro.Linear = true
	ro.Highlight = 2 // blend highlights for maximum recovery range
	ro.Demosaic = LibRawDemosaic(o.Demosaic)
	return ro
}

// LibRawDemosaic mirrors arw2uhdr.Demosaic.libraw.
func LibRawDemosaic(d arw2uhdr.Demosaic) int {
	switch d {
	case arw2uhdr.DemosaicDCB:
		return raw.DemosaicDCB
	case arw2uhdr.DemosaicDHT:
		return raw.DemosaicDHT
	case arw2uhdr.DemosaicVNG:
		return raw.DemosaicVNG
	case arw2uhdr.DemosaicPPG:
		return raw.DemosaicPPG
	case arw2uhdr.DemosaicLinear:
		return raw.DemosaicLinear
	default:
		return raw.DemosaicAHD
	}
}

// Warp mirrors arw2uhdr.Options.warpConfig: the geometric correction the shipped pipeline
// applies, honouring --lens and --vignetting.
//
// It is only half of what [arw2uhdr.NewEmbeddedLensCorrector] does. At [arw2uhdr.LensOff] the
// corrector is not constructed enabled at all and returns the image untouched, so a caller
// driving sonylens directly must check o.Lens itself rather than expect this config to be
// inert — with the lens off there is no correction to configure.
func Warp(o arw2uhdr.Options) sonylens.WarpConfig {
	return sonylens.WarpConfig{
		CropScale:       1.0,
		ApplyCA:         o.Lens == arw2uhdr.LensDistortionCA,
		ApplyVignetting: o.Vignetting,
	}
}

// Register mirrors arw2uhdr.Options.registerOptions: the tuning the shipped [Registrar]
// stage runs the estimator with. Zero fields stay zero, because register.Estimate fills in
// its own defaults and copying those numbers here is how the two drift apart.
//
// o.Register itself is NOT reflected in the result — it is not a tuning knob but a
// stage-presence switch, which the library expresses as a nil or non-nil
// arw2uhdr.Converter.Registrar. A caller driving register directly has to test o.Register
// for itself, exactly as it has to test o.Lens alongside [Warp].
func Register(o arw2uhdr.Options) register.Options {
	return register.Options{
		WorkWidth: o.RegisterTuning.WorkWidth,
		Patch:     o.RegisterTuning.Patch,
		SearchRad: o.RegisterTuning.SearchRad,
		GridX:     o.RegisterTuning.GridX,
		GridY:     o.RegisterTuning.GridY,
	}
}

// BaseFix mirrors arw2uhdr.Options.basefixOptions.
//
// Space and RawLinearLimit stay at their zero values, as they do in the library: neither
// is knowable from Options alone, both are filled in per frame from the decoded file, and
// basefix rejects an unset Space rather than assuming sRGB — which is the guard that
// catches a caller who took this result and used it unmodified.
func BaseFix(o arw2uhdr.Options) basefix.Options {
	bo := basefix.DefaultOptions()
	bo.Enabled = o.BaseFix
	return bo
}

// HDRBuild mirrors arw2uhdr.Options.hdrOptions.
//
// Two fields it cannot fill in: Space and RawLinearLimit. Both come from the file rather
// than from Options — the base JPEG's identified colour space and LibRaw's per-frame
// linear limit — and the library sets them in HDRRenderer.ForScene, after the decode. This
// function leaves Space at color.WorkingSpace (which is what an sRGB base resolves to, and
// every base this project converts is one) and RawLinearLimit at 0, which hdrbuild reads
// as "no measured limit, fall back to the built-in constant".
func HDRBuild(o arw2uhdr.Options) hdrbuild.Options {
	ho := hdrbuild.DefaultOptions()
	switch o.Mode {
	case arw2uhdr.HDRRaw:
		ho.Mode = hdrbuild.ModeRawBoost
	case arw2uhdr.HDRDevelop:
		ho.Mode = hdrbuild.ModeDevelop
	default:
		ho.Mode = hdrbuild.ModeHighlight
	}
	ho.Strength = o.Strength
	// 1.0, not hdrbuild's own 1.5: the shipped --mode highlight rendition ran at
	// Options.Strength 1.0 meaning one stop of display lift, and HighlightStops 1 is what
	// reproduces it (measured: 0 of 27360 samples differ from the pre-A9 rendition at
	// Strength 1, against 13824 differing with 1.5). arw2uhdr.Options.hdrOptions carries
	// the full argument, including why the correspondence holds at Strength 1 only.
	ho.HighlightStops = 1.0
	ho.Threshold = o.Threshold
	ho.RampWidth = o.RampWidth
	ho.MaxBoostStops = o.MaxBoost
	ho.ChromaStrength = o.Chroma
	ho.ChromaTrack = o.ChromaTrack
	ho.BoostCurve = o.BoostCurve
	ho.SynthLift = o.RawLift
	ho.Space = color.WorkingSpace
	return ho
}

// GainMap mirrors arw2uhdr.Options.gainmapOptions. Tools that visualize the map usually
// override ScaleFactor to 1 so no detail is binned away.
//
// [gainmap.Options.AppliedStrength] is set from o.Strength, as the library now does: the
// renderer has already scaled every gain by it, so the declared capacity has to be
// normalised back or the multiplier cancels against a conforming renderer's weight. A tool
// that left it at gainmap's default of 1 would render a strength dial the CLI does not have.
func GainMap(o arw2uhdr.Options) gainmap.Options {
	gmo := gainmap.DefaultOptions()
	gmo.MultiChannel = o.GainMap == arw2uhdr.GainMapRGB
	gmo.MaxBoostStops = o.MaxBoost
	gmo.ScaleFactor = o.GainMapScale
	gmo.NeutralizeHighlights = !o.NoNeutralize
	gmo.AppliedStrength = o.Strength
	gmo.Space = color.WorkingSpace
	return gmo
}

// Encode mirrors arw2uhdr.Options.encodeOptions, including the synthesised sRGB ICC
// profile the Ultra HDR spec asks the primary image to carry and a Sony camera JPEG does
// not supply.
//
// One thing it cannot mirror: the library's encoder re-derives that profile from the base
// JPEG's own evidence (icc.IdentifyJPEG) before handing it to ultrahdr.Encode, so an Adobe
// RGB base is tagged Adobe RGB rather than sRGB. That decision needs the base bytes, which
// an Options-to-Options resolver does not have. For every base this project converts — a
// Sony JPEG, untagged, EXIF-sRGB — the two agree, which is what equiv_test.go checks.
func Encode(o arw2uhdr.Options) ultrahdr.Options {
	eo := ultrahdr.DefaultOptions()
	if o.GainMapQuality > 0 {
		eo.GainMapQuality = o.GainMapQuality
	}
	eo.ICCProfile = icc.SRGBProfile()
	return eo
}
