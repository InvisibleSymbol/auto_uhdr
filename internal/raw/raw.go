// Package raw decodes Sony ARW (and other) raw files to a float image via LibRaw (cgo).
//
// # Build tags
//
// The LibRaw dependency is cgo, so decoding is only available when the package is
// built with cgo enabled. This file and the types it declares are pure Go and build
// everywhere; [Decode] has two implementations selected by build tag:
//
//   - decode_cgo.go   (//go:build cgo)  — the real LibRaw develop
//   - decode_nocgo.go (//go:build !cgo) — a stub that returns [ErrNoCGO]
//
// The two present the same API, so a pure-Go or cross-compiled caller still compiles
// and links; it fails at the point of decoding with an error that says why, rather
// than failing to build at all. Callers that can degrade gracefully should test for
// it with errors.Is(err, raw.ErrNoCGO) — ErrNoCGO is declared in both build modes.
//
// # Vendor inset crop
//
// A Sony ARW stores a few more pixels than the camera is willing to show: LibRaw
// reports raw_inset_crops[0] = 5472x3648 at (12,12) inside the 5496x3672 frame it
// decodes, and the camera JPEG is exactly the 5472x3648 inset. [Opts.ApplyInsetCrop]
// (on by default) discards that border so the decode is already the vendor-intended
// active area; without it, resizing the full frame onto the JPEG grid stretches the
// discarded border into the picture and misaligns the two by 8-11 px on the measured
// samples. [Meta.InsetCrop] reports the rectangle either way.
//
// LibRaw 0.21.2 exposes raw_inset_crops through libraw_data_t but its
// adjust_to_raw_inset_crop() is a C++-only method (the C wrapper arrived in 0.22),
// so the crop is applied here on the decoded buffer.
//
// # Scene linearity
//
// With [Opts.Linear] the develop is scene-linear — gamma_curve(1,1) is a bit-exact
// identity — with one documented exception: Opts.Highlight == 2 runs LibRaw's
// blend_highlights(), which preserves R+G+B but rescales chroma above
// clip = min_c(65535 * pre_mul[c]). [Meta.LinearLimit] reports that level in the
// returned image's [0,1] units (0.430-0.489 on the measured samples): below it the
// develop is exactly linear, above it the blended pixels no longer are. Highlight
// mode 2 is kept because it reconstructs clipped highlights best for gain-map work;
// consumers that need to know where "linear" stops being exact should gate on
// Meta.LinearLimit rather than assume 1.0.
package raw

import "errors"

// ErrNoCGO is what every LibRaw-backed entry point in this package returns (wrapped)
// when the package was built without cgo — CGO_ENABLED=0, or any cross-compile
// without a cgo toolchain for the target. The pure-Go half of the package (the
// options, the metadata types, the inset-crop geometry) works unchanged in that
// build; only the develop itself is unavailable, and it fails with this rather than
// with a link error or a panic.
//
// It is declared in both build modes so that errors.Is(err, ErrNoCGO) compiles and is
// meaningful in a normal cgo build too, where it is simply never returned.
var ErrNoCGO = errors.New("raw: decoding requires cgo and LibRaw; this binary was built with CGO_ENABLED=0")

// Demosaic algorithms (LibRaw user_qual).
const (
	DemosaicLinear = 0
	DemosaicVNG    = 1
	DemosaicPPG    = 2
	DemosaicAHD    = 3
	DemosaicDCB    = 4
	DemosaicDHT    = 11
)

// Output color spaces (LibRaw output_color).
const (
	ColorRaw    = 0
	ColorSRGB   = 1
	ColorAdobe  = 2
	ColorWide   = 3
	ColorProPho = 4
	ColorXYZ    = 5
)

// Opts controls the raw develop.
type Opts struct {
	Linear      bool // true: gamma 1.0 (scene/display-linear); false: default BT.709-ish gamma
	UseCameraWB bool // match the camera's as-shot white balance
	OutputColor int  // ColorSRGB, ...
	Demosaic    int  // DemosaicAHD, ...
	Highlight   int  // 0=clip,1=unclip,2=blend,3-9=reconstruct
	// Flip is LibRaw's user_flip: 0 = no rotation (sensor-native), 3 = 180°,
	// 5 = 90° CCW, 6 = 90° CW, -1 = apply the camera's EXIF orientation. Default 0
	// so the decode stays in the same sensor-native orientation as the stored camera
	// JPEG (which carries an EXIF flag rather than rotated pixels); anything else
	// misaligns portrait frames against their JPEG.
	Flip        int
	HalfSize    bool // half-resolution decode (fast)
	NoAutoScale bool // keep raw scaling (advanced)
	// ApplyInsetCrop crops the decoded frame to the vendor's inset crop rectangle
	// (LibRaw raw_inset_crops[0]) — the active area the camera itself renders, and
	// the one the camera JPEG covers. Default true (see the package doc); turn it
	// off only to inspect the full decoded sensor area. When the file declares no
	// usable inset crop the decode is returned uncropped either way.
	ApplyInsetCrop bool
}

// DefaultOpts returns sensible defaults for matching a camera JPEG.
func DefaultOpts() Opts {
	return Opts{
		Linear: false, UseCameraWB: true, OutputColor: ColorSRGB,
		Demosaic: DemosaicAHD, Highlight: 0, Flip: 0, ApplyInsetCrop: true,
	}
}

// Rect is a pixel rectangle: W×H with its top-left corner at (X,Y).
type Rect struct{ X, Y, W, H int }

// Empty reports whether r covers no pixels.
func (r Rect) Empty() bool { return r.W <= 0 || r.H <= 0 }

// Meta carries basic decode metadata.
type Meta struct {
	Make, Model   string
	Width, Height int // dimensions of the returned image (after any inset crop)
	Bits, Colors  int

	// FullWidth/FullHeight are the decoded frame's dimensions before the inset crop.
	// They equal Width/Height when no crop was applied.
	FullWidth, FullHeight int
	// InsetCrop is the vendor's active-area rectangle (LibRaw raw_inset_crops[0]),
	// expressed in the coordinates of the *uncropped* decoded frame — i.e. already
	// mapped through the decode's flip and half-size scaling. Empty when the file
	// declares none.
	InsetCrop Rect
	// InsetCropApplied reports whether the returned image is that rectangle.
	InsetCropApplied bool
	// LinearLimit is the normalized level up to which the develop is exactly linear.
	// With Opts.Highlight == 2 (blend) LibRaw rescales chroma above
	// clip = min_c(65535 * pre_mul[c]); LinearLimit is that clip in the returned
	// image's [0,1] units (measured 0.430-0.489 on the Sony samples). It is 1.0 for
	// every other Highlight mode, because none of them alters pixels that the
	// pipeline would otherwise reproduce linearly below full scale. See the package
	// doc.
	LinearLimit float64
}

// frameGeom is the LibRaw-reported geometry of one decode, in the form
// [frameGeom.mapInset] needs to place the vendor inset crop in the returned frame.
type frameGeom struct {
	RawW, RawH   int // sizes.raw_width / raw_height: the whole sensor readout
	Left, Top    int // sizes.left_margin / top_margin: where the decoded frame sits in it
	FullW, FullH int // sizes.width / height at full resolution, before any flip
	Flip         int // sizes.flip, as copy_mem_image applies it
	OutW, OutH   int // dimensions of the frame LibRaw actually returned
}

// insetCropAbsent is what LibRaw leaves in cleft/ctop when a file declares no inset
// crop; the fields are ushort, so this is their maximum.
const insetCropAbsent = 0xffff

// insetCropMinFrac is the smallest fraction of the frame an inset crop may claim
// before it is treated as a bogus value rather than an active area. It is the
// default maxcrop of LibRaw's own adjust_to_raw_inset_crop().
const insetCropMinFrac = 0.55

// mapInset places inset — LibRaw's raw_inset_crops[i], given in raw sensor
// coordinates — in the coordinates of the returned frame, accounting for the decoded
// frame's margins, any half-size shrink, and the flip copy_mem_image applies. It
// returns the zero [Rect] when the file declares no usable inset crop, applying the
// same acceptance test as adjust_to_raw_inset_crop().
func (g frameGeom) mapInset(inset Rect) Rect {
	if g.FullW <= 0 || g.FullH <= 0 || g.OutW <= 0 || g.OutH <= 0 {
		return Rect{}
	}
	if inset.Empty() || inset.X >= insetCropAbsent || inset.Y >= insetCropAbsent ||
		inset.X+inset.W > g.RawW || inset.Y+inset.H > g.RawH ||
		inset.W < int(float64(g.FullW)*insetCropMinFrac) ||
		inset.H < int(float64(g.FullH)*insetCropMinFrac) {
		return Rect{}
	}
	// Into the decoded frame's own coordinates, clipped to it.
	x0, y0 := inset.X-g.Left, inset.Y-g.Top
	x1, y1 := min(x0+inset.W, g.FullW), min(y0+inset.H, g.FullH)
	x0, y0 = max(x0, 0), max(y0, 0)
	if x1 <= x0 || y1 <= y0 {
		return Rect{}
	}
	// Pre-flip dimensions of the returned frame: copy_mem_image swaps the axes for
	// flip&4, and a half-size decode has already shrunk both.
	preW, preH := g.OutW, g.OutH
	if g.Flip&4 != 0 {
		preW, preH = preH, preW
	}
	x0, x1 = scaleAxis(x0, preW, g.FullW), scaleAxis(x1, preW, g.FullW)
	y0, y1 = scaleAxis(y0, preH, g.FullH), scaleAxis(y1, preH, g.FullH)
	w, h := x1-x0, y1-y0
	if w <= 0 || h <= 0 {
		return Rect{}
	}
	// Invert flip_index (which maps destination to source): mirror inside the
	// pre-flip frame, then swap the axes.
	if g.Flip&1 != 0 {
		x0 = preW - x0 - w
	}
	if g.Flip&2 != 0 {
		y0 = preH - y0 - h
	}
	if g.Flip&4 != 0 {
		x0, y0, w, h = y0, x0, h, w
	}
	if x0 < 0 || y0 < 0 || x0+w > g.OutW || y0+h > g.OutH {
		return Rect{}
	}
	return Rect{X: x0, Y: y0, W: w, H: h}
}

// scaleAxis rescales a coordinate from a full-resolution axis of length from to the
// returned frame's axis of length to, rounding to nearest.
func scaleAxis(v, to, from int) int { return (v*to + from/2) / from }
