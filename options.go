package arw2uhdr

import (
	"log/slog"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/hdrbuild"
	"github.com/invis/arw2uhdr/internal/icc"
	"github.com/invis/arw2uhdr/internal/raw"
	"github.com/invis/arw2uhdr/internal/sonylens"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// HDRMode selects the HDR-derivation strategy.
type HDRMode int

const (
	// HDRRaw is the default: a JPEG-gated, RAW-luminance-driven boost. The JPEG masks
	// shadows; the boost magnitude comes from how much brighter the RAW is than the
	// JPEG, so bright surfaces lift by their real scene luminance and clipped regions
	// reconstruct genuine RAW detail. Faithful/photographic rather than synthetic pop.
	HDRRaw HDRMode = iota
	// HDRHighlight is the older JPEG-anchored highlight recovery plus a synthetic
	// display boost (punchier, less faithful).
	HDRHighlight
	// HDRDevelop treats the full RAW linear as the HDR image (creative).
	HDRDevelop
)

// LensMode selects how much of the embedded Sony lens profile to apply.
type LensMode int

// The lens-correction modes; [DefaultOptions] uses LensDistortionCA.
const (
	LensOff          LensMode = iota // no geometric correction
	LensDistortion                   // distortion only
	LensDistortionCA                 // distortion + lateral chromatic aberration (default)
)

// GainMapMode selects a luminance or per-channel gain map.
type GainMapMode int

// The gain-map modes. [DefaultOptions] uses GainMapRGB, so that the Chroma dial
// (which only a per-channel map can carry) has an effect out of the box.
const (
	GainMapLuminance GainMapMode = iota // single-channel, luminance only
	GainMapRGB                          // per-channel colour gain map (default)
)

// Demosaic selects the LibRaw demosaic algorithm for the default decoder.
type Demosaic int

// The supported LibRaw demosaic algorithms; [DefaultOptions] uses DemosaicAHD.
const (
	DemosaicAHD Demosaic = iota // adaptive homogeneity-directed (default)
	DemosaicDCB
	DemosaicDHT
	DemosaicVNG
	DemosaicPPG
	DemosaicLinear
)

func (d Demosaic) libraw() int {
	switch d {
	case DemosaicDCB:
		return raw.DemosaicDCB
	case DemosaicDHT:
		return raw.DemosaicDHT
	case DemosaicVNG:
		return raw.DemosaicVNG
	case DemosaicPPG:
		return raw.DemosaicPPG
	case DemosaicLinear:
		return raw.DemosaicLinear
	default:
		return raw.DemosaicAHD
	}
}

// Options configures the default pipeline stages. It is the knob surface the CLI
// exposes; a caller wiring custom stages via [Converter] can ignore the fields a
// replaced stage owns. The zero value is not valid — start from [DefaultOptions].
type Options struct {
	// Decode
	Demosaic Demosaic

	// Lens correction
	Lens       LensMode
	Vignetting bool // experimental radial brightness correction (unvalidated scale)
	Register   bool // residual registration of the RAW to the JPEG grid

	// HDR rendition
	Mode HDRMode
	// Strength scales the boost, and its UNIT DEPENDS ON MODE. In HDRRaw (the default) it is a
	// dimensionless multiplier on the measured RAW/JPEG ratio — 1.0 means "exactly what the RAW
	// says", 2.0 doubles it in the log domain. In HDRHighlight it is genuinely stops of display
	// boost at the plateau. In both, 0 means no boost; negatives are floored at 0.
	Strength float64
	// Threshold is the SDR luma where the boost ramp begins (lower reaches more of the image).
	// At or above 1.0 nothing is boosted, including pure white.
	Threshold float64
	// RampWidth is the luma span over which the boost reaches full strength. 0 is a hard step at
	// Threshold rather than an error.
	RampWidth float64
	MaxBoost  float64 // ceiling on total boost, in stops (soft shoulder)
	// Chroma (raw mode) dials the RGB gain-map saturation in [0,1]: 0 = neutral boost that keeps
	// the JPEG's exact colour (RGB map ≡ single-channel), 1 = full per-channel recovery. ~0.3 adds
	// some real colour without a jarring mid-highlight transition.
	Chroma float64
	// ChromaTrack scales Chroma by JPEG brightness so per-channel colour recovery ramps in with
	// clipping (neutral midtones, full Chroma in the blown highlights). Chroma becomes the peak.
	ChromaTrack bool
	// BoostCurve (raw mode) reshapes the RAW-derived boost from linear (0) toward logarithmic (>0),
	// lifting partially-clipped mid-highlights up toward the recovery ceiling. 0 = linear (default).
	BoostCurve float64
	// RawLift (raw mode) layers a neutral synthetic luma boost on top of the RAW recovery, in stops
	// at the gate plateau, brightening unclipped mid-highlights too (gated by Threshold). 0 = off.
	RawLift float64

	// Gain map + container
	GainMap        GainMapMode
	GainMapScale   int  // downsample factor per dimension (1 = full res)
	GainMapQuality int  // gain-map JPEG quality, 1..100
	NoNeutralize   bool // disable neutralizing per-channel colour in clipped highlights (RGB maps)

	// Logger receives structured progress at Debug level. Defaults to a discard
	// logger when nil.
	Logger *slog.Logger
}

// DefaultOptions returns the validated defaults.
func DefaultOptions() Options {
	return Options{
		Demosaic:       DemosaicAHD,
		Lens:           LensDistortionCA,
		Vignetting:     false,
		Register:       true,
		Mode:           HDRRaw,
		Strength:       1.0, // raw-boost: multiplier on the physical RAW gain (1 = as measured)
		Threshold:      0.5, // JPEG-luma gate; masks shadows (RAW gain is ~0 in midtones anyway)
		RampWidth:      0.35,
		MaxBoost:       3.0,
		Chroma:         0.3,        // gentle per-channel colour; 0 = neutral, 1 = full recovery
		BoostCurve:     0,          // linear recovery; raise for a log-like lift of the mid-highlights
		RawLift:        0,          // no synthetic lift; raise to brighten unclipped mid-highlights
		GainMap:        GainMapRGB, // so the Chroma dial takes effect by default
		GainMapScale:   1,          // full-res: raw-boost carries real recovered detail in the map
		GainMapQuality: ultrahdr.DefaultOptions().GainMapQuality,
		NoNeutralize:   true, // the Chroma dial governs colour now; neutralization is opt-in
	}
}

// The methods below resolve the public Options into the internal per-stage
// option structs the default stage implementations consume.

func (o Options) rawOpts() raw.Opts {
	ro := raw.DefaultOpts()
	ro.Linear = true
	ro.Highlight = 2 // blend highlights for maximum recovery range
	ro.Demosaic = o.Demosaic.libraw()
	return ro
}

func (o Options) warpConfig() sonylens.WarpConfig {
	return sonylens.WarpConfig{
		CropScale:       1.0,
		ApplyCA:         o.Lens == LensDistortionCA,
		ApplyVignetting: o.Vignetting,
	}
}

func (o Options) hdrOptions() hdrbuild.Options {
	ho := hdrbuild.DefaultOptions()
	switch o.Mode {
	case HDRRaw:
		ho.Mode = hdrbuild.ModeRawBoost
	case HDRDevelop:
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
	// Both of the renderer's inputs are in the pipeline's working space by construction:
	// linearizeSRGB decodes the JPEG into it and the raw decode delivers it. Saying so
	// explicitly is what makes hdrbuild take its luma weights from the space's own
	// RGB->XYZ row instead of a hardcoded BT.709 triple. WorkingSpace *is* BT.709, so the
	// numbers do not move — the point is that the assumption is now written down where a
	// future caller feeding wider-gamut pixels has to confront it.
	ho.Space = color.WorkingSpace
	return ho
}

func (o Options) gainmapOptions() gainmap.Options {
	gmo := gainmap.DefaultOptions()
	gmo.MultiChannel = o.GainMap == GainMapRGB
	gmo.MaxBoostStops = o.MaxBoost
	gmo.ScaleFactor = o.GainMapScale
	gmo.NeutralizeHighlights = !o.NoNeutralize
	// Strength is applied upstream by the renderer, so the gain map must be told what it
	// was: the declared capacity is derived from the same gains Strength scaled, and
	// without this normalisation the multiplier divides straight back out of a conforming
	// renderer's weight and the dial does nothing below saturation. See
	// [gainmap.Options.AppliedStrength]. At Strength 1 this is the identity.
	gmo.AppliedStrength = o.Strength
	// Same statement as hdrOptions makes, for the same reason: the luminance behind a
	// single-channel map and the NeutralizeHighlights gate are weighted by the space's
	// own primaries, and this pipeline's pixels are working-space linear.
	gmo.Space = color.WorkingSpace
	return gmo
}

func (o Options) encodeOptions() ultrahdr.Options {
	eo := ultrahdr.DefaultOptions()
	if o.GainMapQuality > 0 {
		eo.GainMapQuality = o.GainMapQuality
	}
	// The Ultra HDR spec says the primary image must carry an ICC profile, and a Sony
	// camera JPEG carries none — it signals sRGB through EXIF ColorSpace=1 / InteropIndex
	// "R98" instead, which all seven sample files do. So the file this tool writes is
	// ambiguous unless it synthesises one. [ultrahdr.Options.ICCProfile] is only consulted
	// when the base has no profile of its own, so a base that came tagged keeps its own.
	//
	// sRGB is the configured default rather than the final answer: [goEncoder.Encode]
	// replaces it from the base's own evidence, because tagging an untagged Adobe RGB
	// JPEG as sRGB would cement an error the file still had enough information to avoid.
	eo.ICCProfile = icc.SRGBProfile()
	return eo
}

func (o Options) logger() *slog.Logger {
	if o.Logger != nil {
		return o.Logger
	}
	return slog.New(slog.DiscardHandler)
}
