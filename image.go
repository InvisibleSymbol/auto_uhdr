package arw2uhdr

import (
	"fmt"
	"image"

	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/raw"
)

// Image is the interleaved RGB float32 buffer the pipeline stages pass to each other.
//
// # Invariant
//
// len(Pix) == W*H*3, with W >= 0 and H >= 0. Pix is row-major with three consecutive
// float32 samples per pixel in red, green, blue order, so the sample for pixel (x,y)
// channel c is at Pix[(y*W+x)*3+c]. There is no stride, no padding and no alpha.
//
// This invariant is load-bearing and it used to be invisible: Image was an alias to an
// internal type, so `go doc` printed the alias and nothing else — not the fields, not the
// length rule, not the fact that every stage indexes Pix without checking it. Measured
// under review finding A6, five of seven deliberately malformed custom stages made the
// pipeline *panic* rather than return an error. [Converter.Convert] now calls
// [Image.Validate] on every image crossing a stage boundary and reports a [StageError]
// wrapping [ErrInvalidImage] instead, so a stage that gets this wrong is diagnosed by name
// rather than by stack trace.
//
// Prefer [NewImage], which cannot produce a malformed image. The struct's fields stay
// exported because assembling one directly is the natural thing to do when a stage already
// has a buffer, and because the pipeline's inner loops index Pix without a method call.
//
// # Value range
//
// Samples are deliberately unclamped. Display-referred stages keep them in [0,1], the HDR
// path carries scene-referred values well above 1.0, and resampling or matrixing can push a
// sample slightly negative. Nothing clamps on the caller's behalf; the encode stage does it
// once, where the range finally has to be honoured.
//
// # Colour space
//
// An Image carries no colour space of its own — see [Scene.BaseSpace] for how the pipeline
// tracks that separately. By convention every image handed between stages holds linear
// light in the pipeline's working space (linear sRGB / BT.709 primaries, D65).
type Image struct {
	W, H int
	Pix  []float32 // len == W*H*3, row-major, RGB
}

// ErrInvalidImage is what [Image.Validate] and [NewImage] report for dimensions or a buffer
// length that break the [Image] invariant. [Converter.Convert] wraps it in a [StageError]
// naming the stage that produced the bad image.
var ErrInvalidImage = imaging.ErrInvalidImage

// NewImage allocates a zeroed w×h image, or reports [ErrInvalidImage] if w or h is negative
// or their pixel count would overflow. Zero is accepted for either dimension: an empty
// image is a legitimate result, not an error.
func NewImage(w, h int) (*Image, error) {
	im, err := imaging.NewChecked(w, h)
	if err != nil {
		return nil, err
	}
	return asImage(im), nil
}

// NewImageFromStd converts any [image.Image] into an Image, reading samples through the
// interface's RGBA method and undoing its 16-bit alpha-premultiplied scaling. The source's
// bounds origin is normalised away. A nil source reports [ErrInvalidImage].
//
// The samples arrive exactly as the source encodes them — a JPEG decoded by image/jpeg is
// still gamma-encoded, not linear — so a caller feeding one to a stage must linearize it
// first. [Options.SourceSpace] is how the built-in pipeline decides which transfer function
// that is.
func NewImageFromStd(src image.Image) (*Image, error) {
	im, err := imaging.FromStdImage(src)
	if err != nil {
		return nil, err
	}
	return asImage(im), nil
}

// Validate reports whether im satisfies the [Image] invariant, describing the first
// violation it finds and wrapping [ErrInvalidImage].
//
// A nil *Image is invalid rather than empty: a nil image is almost always a dropped error
// return, and accepting it silently turns a missing stage into a black frame.
func (im *Image) Validate() error { return im.inner().Validate() }

// Clone returns a deep copy. A nil receiver clones to nil.
func (im *Image) Clone() *Image { return asImage(im.inner().Clone()) }

// At returns the RGB triple at (x,y), clamping the coordinates to the border. An empty, nil
// or malformed image reads as black everywhere rather than panicking.
func (im *Image) At(x, y int) (r, g, b float32) { return im.inner().At(x, y) }

// Set writes the RGB triple at (x,y). Out-of-range coordinates, and a malformed image, are
// ignored rather than panicking.
func (im *Image) Set(x, y int, r, g, b float32) { im.inner().Set(x, y, r, g, b) }

// Resize returns a bilinearly-resampled copy at (nw,nh). A non-positive target yields an
// empty image.
func (im *Image) Resize(nw, nh int) *Image { return asImage(im.inner().Resize(nw, nh)) }

// StdImage returns a read-only [image.Image] view of im, so an Image can be handed to
// anything in the standard library or to an encoder that speaks the interface. It is a
// view, not a copy: later writes through Set are visible through it.
//
// Colours come back as an unexported float colour type whose RGBA method clamps to [0,1]
// and scales to 16 bits, which is the only thing the integer-only [image.Image] contract
// allows. A nil or malformed image presents as an empty view.
func (im *Image) StdImage() image.Image { return im.inner().StdImage() }

// inner reinterprets im as the internal image type. The two have identical underlying
// types by construction, so this is a pointer conversion and costs nothing; the
// invariant_test in internal/imaging and TestImageLayoutMatchesTheInternalOne here are what
// keep that true.
func (im *Image) inner() *imaging.Image { return (*imaging.Image)(im) }

// asImage is inner's inverse, used wherever an internal stage hands back an image.
func asImage(im *imaging.Image) *Image { return (*Image)(im) }

// validateStage checks one image crossing a stage boundary. name says which of the stage's
// images it was, because "render returned an invalid image" and "render was handed one" are
// different bugs in different code.
func validateStage(s Stage, name string, im *Image) error {
	if err := im.Validate(); err != nil {
		return stageErr(s, fmt.Errorf("%s: %w", name, err))
	}
	return nil
}

// Rect is a pixel rectangle: W×H with its top-left corner at (X,Y).
type Rect struct{ X, Y, W, H int }

// Empty reports whether r covers no pixels.
func (r Rect) Empty() bool { return r.W <= 0 || r.H <= 0 }

// RawMeta is what a [RawDecoder] reports about the file it developed.
//
// Like [Image] this was an alias to an internal type, so `go doc` showed none of the fields
// a custom [RawDecoder] has to fill in — including [RawMeta.LinearLimit], which the default
// renderer now reads per frame (review finding R6). It is a defined type here so the
// contract is visible at the point somebody has to implement it.
//
// A decoder that has nothing to say about a field should leave it zero. Zero is the
// documented "not reported" value for LinearLimit and InsetCrop, and the pipeline treats it
// that way rather than guessing.
type RawMeta struct {
	Make, Model   string
	Width, Height int // dimensions of the returned image, after any inset crop
	Bits, Colors  int

	// FullWidth and FullHeight are the decoded frame's dimensions before the vendor inset
	// crop. They equal Width and Height when no crop was applied.
	FullWidth, FullHeight int

	// InsetCrop is the vendor's active-area rectangle, in the coordinates of the
	// *uncropped* decoded frame. Empty when the file declares none. For the RX100M7 this
	// is 5472x3648 at (12,12) inside a 5496x3672 frame — exactly the camera JPEG's
	// dimensions, which is why the default pipeline no longer has to resize.
	InsetCrop Rect

	// InsetCropApplied reports whether the returned image is that rectangle.
	InsetCropApplied bool

	// LinearLimit is the normalised level up to which the develop is exactly linear, or 0
	// for "not reported".
	//
	// LibRaw's highlight-blend mode rebuilds clipped channels from the unclipped ones
	// above clip = min_c(65535*pre_mul[c]), so a sample above that level is a chroma
	// reconstruction sitting above true linear rather than a measurement — measured +0.306
	// to +0.773 stops above linear on this project's samples, at a limit that ranges
	// 0.43024 to 0.48855 across the seven of them. The default renderer drops samples
	// above it from its anchor fit, which is why a constant would be wrong and why this
	// travels with the frame instead of with the [Options].
	LinearLimit float64
}

// rawMetaFrom converts the decoder's internal metadata. It is written out field by field
// rather than as a type conversion because [Rect] and the internal rectangle are distinct
// named types; the compiler therefore catches a field added on the internal side, which a
// blanket conversion would have silently dropped.
func rawMetaFrom(m *raw.Meta) *RawMeta {
	if m == nil {
		return nil
	}
	return &RawMeta{
		Make: m.Make, Model: m.Model,
		Width: m.Width, Height: m.Height,
		Bits: m.Bits, Colors: m.Colors,
		FullWidth: m.FullWidth, FullHeight: m.FullHeight,
		InsetCrop:        Rect{X: m.InsetCrop.X, Y: m.InsetCrop.Y, W: m.InsetCrop.W, H: m.InsetCrop.H},
		InsetCropApplied: m.InsetCropApplied,
		LinearLimit:      m.LinearLimit,
	}
}
