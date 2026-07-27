package arw2uhdr

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/hdrbuild"
	"github.com/invis/arw2uhdr/internal/icc"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/raw"
	"github.com/invis/arw2uhdr/internal/sonylens"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// Image is a scene/display-linear float32 RGB image passed between stages.
type Image = imaging.Image

// RawMeta carries basic metadata from a decoded raw file.
type RawMeta = raw.Meta

// The pipeline is composed of four swappable stages. A caller can replace any of
// them on a [Converter] to plug in, e.g., custom raw handling or an alternative
// Ultra HDR generator, while reusing the rest of the pipeline.

// RawDecoder develops a camera raw file into a scene-linear RGB image.
type RawDecoder interface {
	Decode(ctx context.Context, arwPath string) (*Image, *RawMeta, error)
}

// LensCorrector geometrically (and optionally photometrically) corrects a decoded
// raw so it aligns to the in-camera-corrected JPEG. It may read the raw file again
// for embedded correction metadata.
type LensCorrector interface {
	Correct(ctx context.Context, img *Image, arwPath string) (*Image, error)
}

// HDRRenderer builds the HDR-linear rendition from the linear SDR base and the
// lens-corrected, registered linear RAW (same dimensions).
type HDRRenderer interface {
	Render(ctx context.Context, sdrLinear, rawLinear *Image) (*Image, error)
}

// EncodeResult is what an [UltraHDREncoder] returns.
type EncodeResult struct {
	Data            []byte
	GainMapChannels int
	MaxBoostStops   float64
}

// UltraHDREncoder turns the SDR base JPEG plus the linear SDR/HDR pair into a
// finished Ultra HDR file. Owning both gain-map derivation and container assembly
// lets an alternative backend (e.g. libultrahdr) do it its own way.
type UltraHDREncoder interface {
	Encode(ctx context.Context, baseJPEG []byte, sdrLinear, hdrLinear *Image) (EncodeResult, error)
}

// --- default implementations (the current pure-Go / LibRaw pipeline) ---

// NewLibRawDecoder returns the default LibRaw-backed decoder.
func NewLibRawDecoder(o Options) RawDecoder { return libRawDecoder{opts: o.rawOpts()} }

type libRawDecoder struct{ opts raw.Opts }

func (d libRawDecoder) Decode(ctx context.Context, arwPath string) (*Image, *RawMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return raw.Decode(arwPath, d.opts)
}

// NewEmbeddedLensCorrector returns the default corrector using Sony's embedded profile.
func NewEmbeddedLensCorrector(o Options) LensCorrector {
	return embeddedLensCorrector{enabled: o.Lens != LensOff, warp: o.warpConfig()}
}

type embeddedLensCorrector struct {
	enabled bool
	warp    sonylens.WarpConfig
}

func (c embeddedLensCorrector) Correct(ctx context.Context, img *Image, arwPath string) (*Image, error) {
	if !c.enabled {
		return img, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// These are two different failures and each gets its own message: formatting a
	// nil err with %w renders the literal "%!w(<nil>)", which is what a lens whose
	// profile simply lacks distortion data used to report.
	cp, err := sonylens.ReadARW(arwPath)
	if err != nil {
		return nil, fmt.Errorf("reading embedded lens params: %w", err)
	}
	if !cp.HasDistortion {
		return nil, fmt.Errorf("%w (%s %s)", ErrNoLensProfile, cp.Make, cp.Model)
	}
	return sonylens.Warp(img, cp, c.warp), nil
}

// NewRawBoostRenderer returns the default HDR renderer for o: it runs [hdrbuild]
// in the mode o.Mode selects, which for [DefaultOptions] is the JPEG-gated,
// RAW-luminance-driven boost (hdrbuild.ModeRawBoost). HDRHighlight and HDRDevelop
// select the other two rendition strategies.
func NewRawBoostRenderer(o Options) HDRRenderer { return hdrRenderer{opts: o.hdrOptions()} }

// NewHighlightRenderer returns the default HDR renderer.
//
// Deprecated: the name is misleading — this has built the raw-boost rendition
// since it became the default. Use [NewRawBoostRenderer].
func NewHighlightRenderer(o Options) HDRRenderer { return NewRawBoostRenderer(o) }

type hdrRenderer struct{ opts hdrbuild.Options }

func (r hdrRenderer) Render(ctx context.Context, sdrLinear, rawLinear *Image) (*Image, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	hdr, _, err := hdrbuild.Compute(sdrLinear, rawLinear, r.opts)
	if err != nil {
		return nil, err
	}
	return hdr, nil
}

// NewGoEncoder returns the default pure-Go gain-map + JPEG_R encoder.
func NewGoEncoder(o Options) UltraHDREncoder {
	return goEncoder{gm: o.gainmapOptions(), enc: o.encodeOptions(), log: o.logger()}
}

type goEncoder struct {
	gm  gainmap.Options
	enc ultrahdr.Options
	log *slog.Logger
}

// logger tolerates a zero-value goEncoder, as [Converter]'s other stages do.
func (e goEncoder) logger() *slog.Logger {
	if e.log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return e.log
}

// profileFor picks the ICC profile to attach to a base JPEG that carries none.
//
// configured is what [Options.encodeOptions] resolved, which for this tool's input contract
// — a Sony camera JPEG — is sRGB. The base's own evidence outranks it: [icc.IdentifyJPEG]
// reads an embedded profile first and EXIF ColorSpace / InteropIndex second, so an Adobe RGB
// file that only says so in EXIF is identifiable, and stamping sRGB on it would turn a
// recoverable ambiguity into a wrong answer. A base that already has a profile never reaches
// this decision — [ultrahdr.Encode] leaves it alone — so this only ever fills a gap.
func (e goEncoder) profileFor(baseJPEG, configured []byte) []byte {
	id := icc.IdentifyJPEG(baseJPEG)
	switch id.Space {
	case color.Unknown:
		// No evidence at all. Every reader already treats an untagged JPEG as sRGB, so
		// tagging it sRGB changes no rendering — it only stops the file being ambiguous.
		e.logger().Debug("base JPEG declares no colour space; tagging it sRGB",
			"evidence", id.String())
		return configured
	case color.SRGB, color.LinearSRGB:
		return configured
	default:
		// A known non-sRGB base. Describe what it actually is. This also makes S4 visible
		// rather than silent: the HDR build linearized these pixels as if they were sRGB.
		p, err := icc.Build(icc.BuildOptions{Space: id.Space})
		if err != nil {
			e.logger().Debug("cannot synthesise a profile for the base's colour space",
				"space", id.Space.String(), "err", err)
			return nil
		}
		e.logger().Debug("base JPEG is not sRGB; the linear stages assumed it was",
			"space", id.Space.String(), "evidence", id.String())
		return p
	}
}

func (e goEncoder) Encode(ctx context.Context, baseJPEG []byte, sdrLinear, hdrLinear *Image) (EncodeResult, error) {
	if err := ctx.Err(); err != nil {
		return EncodeResult{}, err
	}
	// ComputeWithStats rather than Compute: MaxBoost caps an absolute value in hdrbuild and a
	// ratio here, so under a hard push some highlights come back dimmer than the HDR image
	// asked for. That loss is otherwise completely invisible — the encoder just clamps. Report
	// it so a caller who pushes --strength can see what it cost instead of guessing.
	gm, meta, stats, err := gainmap.ComputeWithStats(sdrLinear, hdrLinear, e.gm)
	if err != nil {
		return EncodeResult{}, err
	}
	if frac := stats.TruncatedFrac(); frac > 0 {
		e.logger().Debug("gain map truncated by the boost ceiling",
			"truncated_frac", frac,
			"max_boost_stops", e.gm.MaxBoostStops,
			"max_required_stops", max(stats.MaxRequiredLog2[0], stats.MaxRequiredLog2[1], stats.MaxRequiredLog2[2]),
			"saturated_frac", stats.SaturatedFrac())
	}
	enc := e.enc
	enc.ICCProfile = e.profileFor(baseJPEG, e.enc.ICCProfile)
	data, err := ultrahdr.Encode(baseJPEG, gm, meta, enc)
	if err != nil {
		return EncodeResult{}, err
	}
	return EncodeResult{
		Data:            data,
		GainMapChannels: gm.Channels,
		MaxBoostStops:   max(meta.MaxLog2[0], meta.MaxLog2[1], meta.MaxLog2[2]),
	}, nil
}
