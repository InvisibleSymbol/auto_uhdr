// Package toolopts resolves the public [arw2uhdr.Options] — the shipped configuration,
// either [arw2uhdr.DefaultOptions] or whatever the convert flags parsed — into the
// per-stage option structs the tools/ commands feed to hdrbuild, gainmap, raw and
// ultrahdr directly.
//
// It exists because the equivalent resolvers on arw2uhdr.Options (rawOpts, hdrOptions,
// gainmapOptions, encodeOptions) and Demosaic.libraw are unexported, so a command outside
// the root package cannot call them. Every tool that hand-rolled its own copy has drifted:
// four of them were still rendering hdrbuild.DefaultOptions() (= ModeHighlight) long after
// the shipped default became ModeRawBoost, and showcase carried a verbatim copy of
// Demosaic.libraw. Mirroring the mapping exactly once, here, confines that drift risk to a
// single tested file. If the root package ever exports its resolvers, delete this package
// and call them instead.
package toolopts

import (
	"fmt"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/hdrbuild"
	"github.com/invis/arw2uhdr/internal/raw"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// ModeNames lists the --hdr-mode spellings accepted by [ParseMode], for flag help.
const ModeNames = "raw | highlight | develop"

// ParseMode maps an --hdr-mode string to the public mode, using the same spellings the
// CLI accepts. The zero value of the returned mode is the shipped default (raw).
func ParseMode(s string) (arw2uhdr.HDRMode, error) {
	switch s {
	case "raw":
		return arw2uhdr.HDRRaw, nil
	case "highlight":
		return arw2uhdr.HDRHighlight, nil
	case "develop":
		return arw2uhdr.HDRDevelop, nil
	default:
		return arw2uhdr.HDRRaw, fmt.Errorf("unknown hdr mode %q (%s)", s, ModeNames)
	}
}

// HDRBuild mirrors arw2uhdr.Options.hdrOptions.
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
	ho.Threshold = o.Threshold
	ho.RampWidth = o.RampWidth
	ho.MaxBoostStops = o.MaxBoost
	ho.ChromaStrength = o.Chroma
	ho.ChromaTrack = o.ChromaTrack
	ho.BoostCurve = o.BoostCurve
	ho.SynthLift = o.RawLift
	return ho
}

// Raw mirrors arw2uhdr.Options.rawOpts. Callers wanting a faster preview set HalfSize on
// the result.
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

// GainMap mirrors arw2uhdr.Options.gainmapOptions. Tools that visualize the map usually
// override ScaleFactor to 1 so no detail is binned away.
func GainMap(o arw2uhdr.Options) gainmap.Options {
	gmo := gainmap.DefaultOptions()
	gmo.MultiChannel = o.GainMap == arw2uhdr.GainMapRGB
	gmo.MaxBoostStops = o.MaxBoost
	gmo.ScaleFactor = o.GainMapScale
	gmo.NeutralizeHighlights = !o.NoNeutralize
	return gmo
}

// Encode mirrors arw2uhdr.Options.encodeOptions.
func Encode(o arw2uhdr.Options) ultrahdr.Options {
	eo := ultrahdr.DefaultOptions()
	if o.GainMapQuality > 0 {
		eo.GainMapQuality = o.GainMapQuality
	}
	return eo
}
