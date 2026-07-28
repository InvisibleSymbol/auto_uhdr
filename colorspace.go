package arw2uhdr

import (
	"log/slog"

	"github.com/invis/arw2uhdr/internal/color"
)

// ColorSpace names the RGB colour space a set of *encoded* pixels lives in: a pair of
// primaries and a transfer function.
//
// It exists because the pipeline used to have exactly one answer. Every base JPEG was
// linearized with the sRGB curve and every luma was weighted with BT.709 coefficients,
// whatever the file said (review finding S4). That is right for a Sony camera JPEG and
// wrong for a Display P3 or Adobe RGB one, and wrong in the way that is hardest to
// notice: the error is per-channel, so it tints highlights rather than shifting
// brightness honestly.
//
// The zero value is [SpaceAuto], which means "work it out from the file". That is the
// right default and it is not the same as sRGB — see [Options.SourceSpace].
type ColorSpace uint8

// The colour spaces this package can identify, linearize and tag.
//
// Each is defined as a conversion of internal/color's own constant rather than a literal,
// so the public numbering cannot drift away from the implementation's: adding a space
// there adds it here with the same value, and reordering there is a compile-time
// renumbering here rather than a silent remapping of saved settings.
const (
	// SpaceAuto identifies the space from the file: an embedded ICC profile first, then
	// EXIF ColorSpace / InteropIndex, and sRGB as the documented last resort.
	SpaceAuto = ColorSpace(color.Unknown)
	// SpaceSRGB is IEC 61966-2-1 — BT.709 primaries, D65, the piecewise sRGB curve. This
	// is what every camera JPEG this tool was built for contains.
	SpaceSRGB = ColorSpace(color.SRGB)
	// SpaceLinearSRGB is sRGB's primaries with no transfer function. It is the pipeline's
	// internal working space; as a *source* space it describes a linear-light JPEG, which
	// is unusual but not impossible.
	SpaceLinearSRGB = ColorSpace(color.LinearSRGB)
	// SpaceDisplayP3 is the DCI-P3 primaries on D65 with the sRGB transfer function.
	SpaceDisplayP3 = ColorSpace(color.DisplayP3)
	// SpaceAdobeRGB is Adobe RGB (1998) / opRGB: a wider green primary and a pure
	// 2.19921875 power law.
	SpaceAdobeRGB = ColorSpace(color.AdobeRGB)
	// SpaceBT2020 is Rec. 2020 with its SDR transfer function (not PQ, not HLG).
	SpaceBT2020 = ColorSpace(color.BT2020)
)

// Spaces returns every colour space this package can name, excluding [SpaceAuto]. The
// order is stable; it is what a front end should offer for a --color-space flag.
func Spaces() []ColorSpace {
	in := color.Spaces()
	out := make([]ColorSpace, 0, len(in))
	for _, s := range in {
		out = append(out, ColorSpace(s))
	}
	return out
}

// String returns the canonical machine-readable name, e.g. "display-p3". [SpaceAuto]
// renders as "unknown", because that is what it is before a file has been looked at.
func (s ColorSpace) String() string { return color.Space(s).String() }

// Label returns the human-readable name, e.g. "Adobe RGB (1998)".
func (s ColorSpace) Label() string { return color.Space(s).Label() }

// Valid reports whether s names a real space. [SpaceAuto] is not valid in that sense —
// it is a request, not a space — which is exactly the distinction a stage handed one
// needs to make.
func (s ColorSpace) Valid() bool { return color.Space(s).Valid() }

// MarshalText implements [encoding.TextMarshaler], so a ColorSpace round-trips through
// JSON, a config file or a flag as its name rather than as a number.
func (s ColorSpace) MarshalText() ([]byte, error) { return color.Space(s).MarshalText() }

// UnmarshalText implements [encoding.TextUnmarshaler].
func (s *ColorSpace) UnmarshalText(b []byte) error {
	var in color.Space
	if err := in.UnmarshalText(b); err != nil {
		return err
	}
	*s = ColorSpace(in)
	return nil
}

// Scene is what the pipeline learned about one particular frame, handed to the stages
// that need it before they run on it.
//
// [Options] is resolved once, before any file is opened; some of what a stage needs is
// only knowable per frame. [RawMeta.LinearLimit] is the case that forced this: it ranges
// 0.43024-0.48855 across this project's seven samples, so a constant in Options would be
// wrong for six of them, and the renderer that has to drop samples above it can only get
// it from the decode (review finding R6). The base JPEG's colour space is the same shape
// of problem.
//
// A stage opts in by implementing [SceneRenderer], [SceneEncoder] or [SceneRegistrar],
// each of which returns a copy of the stage configured for this frame. A stage that does
// not implement them is used as-is, so this is additive: custom stages written against
// the older interfaces keep working, they just do not get the extra facts.
type Scene struct {
	// Raw is what the [RawDecoder] reported. Never nil inside [Converter.Convert]; a
	// decoder that returns nil metadata gets an empty one substituted so a stage does not
	// have to nil-check on the hot path.
	Raw *RawMeta

	// BaseSpace is the colour space the base JPEG's encoded pixels are in, after
	// [Options.SourceSpace] and the file's own evidence have been reconciled. It is never
	// [SpaceAuto] here: by the time a Scene exists the question has been answered.
	BaseSpace ColorSpace

	// BaseWidth and BaseHeight are the base JPEG's dimensions, which are also the
	// dimensions of every linear image the render and encode stages see.
	BaseWidth, BaseHeight int

	// Log is the pipeline's logger, never nil. A stage built by [New] captured the logger
	// from the [Options] it was constructed with; adopting this one instead is what makes
	// [Converter.Log] the single source of truth for a Converter whose logger was changed
	// after construction.
	Log *slog.Logger
}

// logger tolerates a Scene assembled by hand with no logger.
func (s Scene) logger() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}

// resolveSpace decides what colour space a base JPEG's pixels are in.
//
// An explicit [Options.SourceSpace] wins outright: it is the caller overriding the file,
// which is the only way to convert a JPEG whose own metadata is wrong. Otherwise the
// file's own evidence decides, and only when the file says nothing at all does this fall
// back to sRGB — logged, because "the file did not say and I assumed sRGB" is a different
// claim from "the file said sRGB" and the difference is what you want in the log when a
// photograph comes out the wrong colour.
func resolveSpace(want ColorSpace, id color.Space, evidence string, log *slog.Logger) ColorSpace {
	if want.Valid() {
		log.Debug("base colour space set by options", "space", want.String(), "file_evidence", evidence)
		return want
	}
	if id.Valid() {
		return ColorSpace(id)
	}
	log.Debug("base JPEG declares no colour space; assuming sRGB", "evidence", evidence)
	return SpaceSRGB
}
