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
	"github.com/invis/arw2uhdr/internal/register"
	"github.com/invis/arw2uhdr/internal/sonylens"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// The pipeline is composed of five swappable stages. A caller can replace any of them on
// a [Converter] to plug in, e.g., custom raw handling, a different alignment strategy or
// an alternative Ultra HDR generator, while reusing the rest of the pipeline.
//
// Every stage takes a context and every implementation here checks it on entry, because
// each of them is seconds of work on a 20 MP frame. [Converter.Convert] validates the
// images crossing each boundary — see [Image] — so a stage that returns a malformed one
// produces a [StageError] naming it rather than a panic in a worker goroutine.

// RawDecoder develops a camera raw file into a scene-linear RGB image, in the pipeline's
// working space (linear light on BT.709 primaries, D65).
//
// The returned [RawMeta] may be nil; [Converter.Convert] substitutes an empty one. Filling
// in [RawMeta.LinearLimit] is worth the trouble for a custom decoder: the default renderer
// uses it to exclude reconstructed highlights from its anchor fit.
type RawDecoder interface {
	Decode(ctx context.Context, arwPath string) (*Image, *RawMeta, error)
}

// LensCorrector geometrically (and optionally photometrically) corrects a decoded raw so
// it aligns to the in-camera-corrected JPEG. It may read the raw file again for embedded
// correction metadata.
type LensCorrector interface {
	Correct(ctx context.Context, img *Image, arwPath string) (*Image, error)
}

// Registration reports what a [Registrar] did, in the resolution-independent form
// [register.Affine] uses: a sample of the moving image is taken at
// (Sx*x + OxFrac*W, Sy*y + OyFrac*H) for each output pixel (x,y).
type Registration struct {
	// Applied is false when the stage decided to leave the image alone, in which case the
	// remaining fields describe the identity.
	Applied bool
	// Sx and Sy are the dimensionless residual scale.
	Sx, Sy float64
	// OxFrac and OyFrac are the residual translation as fractions of width and height.
	OxFrac, OyFrac float64
}

// identityRegistration is what a nil [Registrar], or one that declined, leaves in [Result].
func identityRegistration() Registration { return Registration{Sx: 1, Sy: 1} }

// Registrar removes the residual misalignment between the decoded raw and the camera
// JPEG's own grid. It returns the raw resampled onto ref's grid.
//
// It is a stage rather than a hardcoded step because it is the expensive one: profiled
// over a batch it was 10.78 s of 23.59 s wall clock and 1931 MiB of 2927 MiB allocated —
// 46% of the conversion — with no way to tune, replace or instrument it (review finding
// A2). A nil Registrar on a [Converter] means no registration, which is the same thing
// --no-register always meant.
//
// ref is the base JPEG exactly as decoded, which is to say still gamma-encoded; mov is the
// lens-corrected raw in linear light, already at ref's dimensions. That the two are in
// different transfer functions is deliberate and measured, not an oversight: the estimator
// matches local gradient structure, the encoded JPEG is where that structure has the most
// contrast in the midtones the patch grid samples, and the shipped alignment is the one
// fitted this way. A replacement is free to linearize ref itself.
type Registrar interface {
	Register(ctx context.Context, ref, mov *Image) (*Image, Registration, error)
}

// HDRRenderer builds the HDR-linear rendition from the linear SDR base and the
// lens-corrected, registered linear RAW (same dimensions). Both are in the base image's
// primaries — see [Scene.BaseSpace] — with no transfer function applied.
type HDRRenderer interface {
	Render(ctx context.Context, sdrLinear, rawLinear *Image) (*Image, error)
}

// RenderStats is what a render measured about the scene it just built. It is the
// difference between a ceiling that bound and one that could not have.
type RenderStats struct {
	// Anchor is the fitted per-channel anchor relating the RAW's scale to the JPEG's, and
	// AnchorAtWhite is the same fit evaluated where the JPEG clips — the tone at which the
	// whole highlight recovery actually happens.
	Anchor        [3]float64
	AnchorAtWhite [3]float64
	// MaxBoostStops and MeanBoostStops are the largest and mean boost actually applied.
	// When ClampedFrac is 0, MaxBoostStops is also the scene's structural ceiling under
	// these options: no [Options.MaxBoost] above it can change the output, which is why a
	// MaxBoost that looks like it is not being reached usually is not being reached.
	MaxBoostStops  float64
	MeanBoostStops float64
	// ClampedFrac is the fraction of pixels whose requested boost [Options.MaxBoost]
	// actually cut. 0 means the ceiling was inert.
	ClampedFrac float64
}

// StatsRenderer is an [HDRRenderer] that can also report what it measured.
//
// It is a separate optional interface rather than a wider Render signature so that a
// custom renderer written against [HDRRenderer] keeps compiling. [Converter.Convert]
// prefers RenderWithStats when the renderer offers it and fills in [Result.Render]; the
// default renderer does.
type StatsRenderer interface {
	HDRRenderer
	RenderWithStats(ctx context.Context, sdrLinear, rawLinear *Image) (*Image, RenderStats, error)
}

// GainMapMetadata is the hdrgm/ISO 21496-1 metadata describing how to apply a [GainMap],
// all in the log2 domain and all per-channel where the format allows it.
type GainMapMetadata struct {
	// MultiChannel is true for a three-channel map, false for a luminance one. A
	// luminance map still fills index 0 of the arrays below.
	MultiChannel bool
	// MinLog2 and MaxLog2 bracket the encoded gain range, in stops.
	MinLog2, MaxLog2 [3]float64
	// Gamma is the encoding gamma applied to each channel's normalised gain.
	Gamma [3]float64
	// OffsetSDR and OffsetHDR are the small epsilons added before the ratio is taken, so
	// that black does not divide by zero.
	OffsetSDR, OffsetHDR [3]float64
	// CapacityMin and CapacityMax are the display headroom, in stops, over which a
	// renderer should ramp the map in and reach full weight. CapacityMax is normalised by
	// [Options.Strength], so it is the headroom this scene would have needed at strength
	// 1; that is what makes the strength dial scale rendered output instead of cancelling
	// against a conforming renderer's own weight.
	CapacityMin, CapacityMax float64
	// BaseIsHDR is false for every file this pipeline writes: the base is the SDR camera
	// JPEG.
	BaseIsHDR bool
}

// GainMapStats reports what encoding the gain map had to give up.
type GainMapStats struct {
	// Samples is the number of source samples examined per channel.
	Samples int
	// TruncatedFrac is the fraction of samples whose required boost exceeded MaxLog2 and
	// was clamped to the top of the code range, and SaturatedFrac the fraction of encoded
	// bytes that came out 255. Truncation is otherwise completely invisible — the encoder
	// simply clamps and the reconstructed highlight comes back dimmer than the HDR image
	// asked for.
	TruncatedFrac, SaturatedFrac float64
	// MaxRequiredStops is the largest boost the HDR image asked for per channel, before
	// capping. Subtract [GainMapMetadata.MaxLog2] for the worst overshoot.
	MaxRequiredStops [3]float64
}

// GainMap is the encoded gain map an [UltraHDREncoder] produced, with the metadata and
// measurements that go with it.
//
// It is here because it used to be unreachable. [EncodeResult] reported the channel count
// and the peak boost and dropped everything else, so a caller who wanted to inspect,
// visualise or diff the map — the one artefact this tool exists to produce — had to
// re-run the computation with the internals it could not import (review finding A8).
type GainMap struct {
	// W and H are the map's own dimensions, which are the base image's divided by
	// ScaleFactor and rounded up.
	W, H int
	// Channels is 1 for a luminance map or 3 for a per-channel one.
	Channels int
	// Pix is the quantised map, row-major, len == W*H*Channels.
	Pix []uint8
	// ScaleFactor is the integer downsample factor per dimension that was used, so the
	// binning can be inverted exactly. 0 means unknown.
	ScaleFactor int

	Metadata GainMapMetadata
	Stats    GainMapStats
}

// Image returns the map as a float32 [Image] with the codes scaled to [0,1], for
// visualisation or comparison. A three-channel map becomes an RGB image; a luminance map
// is replicated across all three channels. It is a copy: writing to it does not touch Pix.
func (gm *GainMap) Image() *Image {
	if gm == nil {
		return &Image{}
	}
	in := &gainmap.GainMap{W: gm.W, H: gm.H, Channels: gm.Channels, Pix: gm.Pix, ScaleFactor: gm.ScaleFactor}
	return asImage(in.ToImage())
}

// EncodeResult is what an [UltraHDREncoder] returns.
type EncodeResult struct {
	// Data is the finished Ultra HDR file.
	Data []byte
	// GainMapChannels and MaxBoostStops summarise the map; they are kept as their own
	// fields because they predate GainMap and callers read them.
	GainMapChannels int
	MaxBoostStops   float64
	// GainMap is the map itself. An encoder may leave it nil — a backend that assembles
	// the container out of process may genuinely not have it — so a caller must nil-check.
	// The default encoder always fills it in, at no extra cost: it is the same buffer the
	// encode already built.
	GainMap *GainMap
}

// UltraHDREncoder turns the SDR base JPEG plus the linear SDR/HDR pair into a finished
// Ultra HDR file. Owning both gain-map derivation and container assembly lets an
// alternative backend (e.g. libultrahdr) do it its own way.
//
// baseJPEG is what ends up in the output as the primary image, and sdrLinear MUST be the
// linearisation of those exact bytes. The two can only disagree if something upstream
// rewrote one without the other, and the failure is silent — see [Options.BaseFix].
type UltraHDREncoder interface {
	Encode(ctx context.Context, baseJPEG []byte, sdrLinear, hdrLinear *Image) (EncodeResult, error)
}

// The optional interfaces below let a stage be configured per frame. Each returns a copy
// of the stage specialised for one [Scene]; the receiver is not modified, which is what
// keeps a [Converter] safe to use from several goroutines at once.

// SceneRegistrar is a [Registrar] that wants the per-frame facts in a [Scene].
type SceneRegistrar interface {
	Registrar
	ForScene(s Scene) Registrar
}

// SceneRenderer is an [HDRRenderer] that wants the per-frame facts in a [Scene]. The
// default renderer implements it to pick up [RawMeta.LinearLimit] and the base's colour
// space, neither of which is knowable when [Options] is resolved.
type SceneRenderer interface {
	HDRRenderer
	ForScene(s Scene) HDRRenderer
}

// SceneEncoder is an [UltraHDREncoder] that wants the per-frame facts in a [Scene].
type SceneEncoder interface {
	UltraHDREncoder
	ForScene(s Scene) UltraHDREncoder
}

// --- default implementations (the current pure-Go / LibRaw pipeline) ---

// NewLibRawDecoder returns the default LibRaw-backed decoder.
func NewLibRawDecoder(o Options) RawDecoder { return libRawDecoder{opts: o.rawOpts()} }

type libRawDecoder struct{ opts raw.Opts }

func (d libRawDecoder) Decode(ctx context.Context, arwPath string) (*Image, *RawMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	img, meta, err := raw.Decode(arwPath, d.opts)
	if err != nil {
		return nil, nil, err
	}
	return asImage(img), rawMetaFrom(meta), nil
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
	return asImage(sonylens.Warp(img.inner(), cp, c.warp)), nil
}

// NewAffineRegistrar returns the default residual-alignment stage: an anisotropic scale
// plus translation, fitted over a grid of patches and applied by resampling.
//
// It is built from [Options.RegisterTuning] and always returns a working stage;
// [Options.Register] is honoured by [New], which simply leaves [Converter.Registrar] nil
// when registration is off. A caller assembling a Converter by hand therefore says what it
// wants by setting the field or not, and there is no second switch to disagree with it.
func NewAffineRegistrar(o Options) Registrar { return affineRegistrar{opts: o.registerOptions()} }

type affineRegistrar struct {
	opts register.Options
	log  *slog.Logger
}

// ForScene adopts the pipeline's logger. It goes through Scene.logger rather than taking
// Scene.Log directly so that a Scene assembled by hand, which the doc's "never nil" promise
// does not bind, cannot un-set a logger this stage already had.
func (r affineRegistrar) ForScene(s Scene) Registrar { r.log = s.logger(); return r }

func (r affineRegistrar) Register(ctx context.Context, ref, mov *Image) (*Image, Registration, error) {
	if err := ctx.Err(); err != nil {
		return nil, Registration{}, err
	}
	aff := register.Estimate(ref.inner(), mov.inner(), r.opts)
	out := aff.Apply(mov.inner(), ref.W, ref.H)
	if r.log != nil {
		r.log.Debug("registered", "sx", aff.Sx, "sy", aff.Sy, "ox_frac", aff.OxFrac, "oy_frac", aff.OyFrac)
	}
	return asImage(out), Registration{Applied: true, Sx: aff.Sx, Sy: aff.Sy, OxFrac: aff.OxFrac, OyFrac: aff.OyFrac}, nil
}

// NewRawBoostRenderer returns the default HDR renderer for o: it runs [hdrbuild]
// in the mode o.Mode selects, which for [DefaultOptions] is the JPEG-gated,
// RAW-luminance-driven boost (hdrbuild.ModeRawBoost). HDRHighlight and HDRDevelop
// select the other two rendition strategies.
//
// The returned renderer implements [SceneRenderer] and [StatsRenderer]: given a [Scene] it
// picks up that frame's [RawMeta.LinearLimit] and the base's colour space, and it reports
// what the build measured.
func NewRawBoostRenderer(o Options) HDRRenderer { return hdrRenderer{opts: o.hdrOptions()} }

// NewHighlightRenderer returns the default HDR renderer.
//
// Deprecated: the name is misleading — this has built the raw-boost rendition
// since it became the default. Use [NewRawBoostRenderer].
func NewHighlightRenderer(o Options) HDRRenderer { return NewRawBoostRenderer(o) }

type hdrRenderer struct{ opts hdrbuild.Options }

// ForScene specialises the renderer for one frame. Both facts it takes are per-file:
// LinearLimit varies 0.43024-0.48855 across this project's seven samples, and the base's
// colour space decides which primaries the luma weights come from.
func (r hdrRenderer) ForScene(s Scene) HDRRenderer {
	if s.Raw != nil {
		r.opts.RawLinearLimit = s.Raw.LinearLimit
	}
	if s.BaseSpace.Valid() {
		r.opts.Space = color.Space(s.BaseSpace)
	}
	return r
}

func (r hdrRenderer) Render(ctx context.Context, sdrLinear, rawLinear *Image) (*Image, error) {
	img, _, err := r.RenderWithStats(ctx, sdrLinear, rawLinear)
	return img, err
}

func (r hdrRenderer) RenderWithStats(ctx context.Context, sdrLinear, rawLinear *Image) (*Image, RenderStats, error) {
	if err := ctx.Err(); err != nil {
		return nil, RenderStats{}, err
	}
	hdr, st, err := hdrbuild.ComputeWithStats(sdrLinear.inner(), rawLinear.inner(), r.opts)
	if err != nil {
		return nil, RenderStats{}, err
	}
	return asImage(hdr), RenderStats{
		Anchor:         st.Anchor,
		AnchorAtWhite:  st.AnchorAtWhite,
		MaxBoostStops:  st.MaxBoost,
		MeanBoostStops: st.MeanBoost,
		ClampedFrac:    st.ClampedFrac,
	}, nil
}

// NewGoEncoder returns the default pure-Go gain-map + JPEG_R encoder.
func NewGoEncoder(o Options) UltraHDREncoder {
	return goEncoder{gm: o.gainmapOptions(), enc: o.encodeOptions(), log: o.logger()}
}

type goEncoder struct {
	gm    gainmap.Options
	enc   ultrahdr.Options
	log   *slog.Logger
	space ColorSpace
}

// ForScene adopts the pipeline's logger and the base's measured colour space, so the
// gain map's luminance is weighted by the primaries the base actually has.
func (e goEncoder) ForScene(s Scene) UltraHDREncoder {
	e.log = s.logger()
	if s.BaseSpace.Valid() {
		e.space = s.BaseSpace
		e.gm.Space = color.Space(s.BaseSpace)
	}
	return e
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
// — a Sony camera JPEG — is sRGB. The base's own evidence outranks it, and a [Scene]'s
// resolved space outranks both, since that is where an explicit [Options.SourceSpace] has
// already been reconciled with the file. A base that already has a profile never reaches
// this decision — [ultrahdr.Encode] leaves it alone — so this only ever fills a gap.
func (e goEncoder) profileFor(baseJPEG, configured []byte) []byte {
	space := e.space
	evidence := "scene"
	if !space.Valid() {
		id := icc.IdentifyJPEG(baseJPEG)
		space, evidence = ColorSpace(id.Space), id.String()
	}
	switch color.Space(space) {
	case color.Unknown:
		// No evidence at all. Every reader already treats an untagged JPEG as sRGB, so
		// tagging it sRGB changes no rendering — it only stops the file being ambiguous.
		e.logger().Debug("base JPEG declares no colour space; tagging it sRGB", "evidence", evidence)
		return configured
	case color.SRGB, color.LinearSRGB:
		return configured
	default:
		// A known non-sRGB base. Describe what it actually is.
		p, err := icc.Build(icc.BuildOptions{Space: color.Space(space)})
		if err != nil {
			e.logger().Debug("cannot synthesise a profile for the base's colour space",
				"space", space.String(), "err", err)
			return nil
		}
		e.logger().Debug("tagging the base with its measured colour space",
			"space", space.String(), "evidence", evidence)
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
	gm, meta, stats, err := gainmap.ComputeWithStats(sdrLinear.inner(), hdrLinear.inner(), e.gm)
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
		GainMap: &GainMap{
			W: gm.W, H: gm.H, Channels: gm.Channels, Pix: gm.Pix, ScaleFactor: gm.ScaleFactor,
			Metadata: GainMapMetadata{
				MultiChannel: meta.MultiChannel,
				MinLog2:      meta.MinLog2, MaxLog2: meta.MaxLog2, Gamma: meta.Gamma,
				OffsetSDR: meta.OffsetSDR, OffsetHDR: meta.OffsetHDR,
				CapacityMin: meta.CapacityMin, CapacityMax: meta.CapacityMax,
				BaseIsHDR: meta.BaseIsHDR,
			},
			Stats: GainMapStats{
				Samples:          stats.Samples,
				TruncatedFrac:    stats.TruncatedFrac(),
				SaturatedFrac:    stats.SaturatedFrac(),
				MaxRequiredStops: stats.MaxRequiredLog2,
			},
		},
	}, nil
}

// compile-time proof that the default stages offer the optional interfaces the pipeline
// looks for. A missing method here is a silent loss of function otherwise: Convert would
// simply not specialise the stage and the frame would render with the package defaults.
var (
	_ SceneRegistrar = affineRegistrar{}
	_ SceneRenderer  = hdrRenderer{}
	_ StatsRenderer  = hdrRenderer{}
	_ SceneEncoder   = goEncoder{}
	_ imaging.Image  = imaging.Image(Image{})
)
