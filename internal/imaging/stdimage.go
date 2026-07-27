package imaging

import (
	"fmt"
	"image"
	stdcolor "image/color"
)

// RGBFloat is one [Image] pixel presented as a standard-library [stdcolor.Color].
//
// It exists because the standard colour models are all integer and all bounded,
// and this pipeline's pixels are neither. Holding the float32 samples means a
// caller who type-asserts the result of [StdView.At] gets the exact value back,
// including the above-1.0 samples the HDR path carries; only the RGBA method, which
// the interface forces to return 16-bit alpha-premultiplied integers, has to clamp.
type RGBFloat struct{ R, G, B float32 }

// RGBA implements [stdcolor.Color]. Samples are clamped to [0,1] and scaled to the
// 16-bit range the interface specifies, and alpha is always opaque. The clamp is
// lossy by necessity: there is no unbounded colour model in the standard library to
// convert into.
func (c RGBFloat) RGBA() (r, g, b, a uint32) {
	to16 := func(v float32) uint32 {
		switch {
		case v <= 0 || v != v: // NaN maps to black rather than to an arbitrary integer
			return 0
		case v >= 1:
			return 0xffff
		}
		return uint32(float64(v)*0xffff + 0.5)
	}
	return to16(c.R), to16(c.G), to16(c.B), 0xffff
}

// RGBFloatModel converts any [stdcolor.Color] to an [RGBFloat], undoing the 16-bit
// scaling. Values that were already RGBFloat pass through untouched, so a round trip
// through the model is exact and does not clamp.
var RGBFloatModel = stdcolor.ModelFunc(func(c stdcolor.Color) stdcolor.Color {
	if f, ok := c.(RGBFloat); ok {
		return f
	}
	r, g, b, _ := c.RGBA()
	const inv = 1.0 / 0xffff
	return RGBFloat{float32(float64(r) * inv), float32(float64(g) * inv), float32(float64(b) * inv)}
})

// StdView adapts an [Image] to the standard library's [image.Image] interface so it
// can be handed to image/png, image/jpeg, image/draw and anything else that speaks
// that interface.
//
// It is a view, not a copy: it holds the Image and reads through to it, so writes to
// the Image are visible through the view and the view must not outlive the pixel
// data's usefulness. It is read-only — there is no Set — because [Image.Set] is
// already the right way to write and a second mutating path invites the two to
// disagree about the invariant.
//
// Image cannot implement image.Image directly: its own At returns three float32
// values, which is the signature every stage in this pipeline wants, and image.Image
// wants a single color.Color. Rather than compromise the hot signature for the
// benefit of the boundary, the boundary gets an adapter.
type StdView struct{ im *Image }

// StdImage returns a read-only [image.Image] view of im. A nil or malformed image
// views as an empty image rather than panicking when the standard library walks it.
func (im *Image) StdImage() StdView { return StdView{im: im} }

// ColorModel implements [image.Image].
func (v StdView) ColorModel() stdcolor.Model { return RGBFloatModel }

// Bounds implements [image.Image]. The rectangle always starts at the origin.
func (v StdView) Bounds() image.Rectangle {
	if !v.im.valid() {
		return image.Rectangle{}
	}
	return image.Rect(0, 0, v.im.W, v.im.H)
}

// At implements [image.Image], returning an [RGBFloat]. Out-of-bounds coordinates
// read as the clamped border pixel, matching [Image.At], because that is what every
// other sampler in this package does and having the two disagree at the edges is a
// bug that only shows up on one-pixel seams.
func (v StdView) At(x, y int) stdcolor.Color {
	r, g, b := v.im.At(x, y)
	return RGBFloat{r, g, b}
}

// FromStdImage converts any [image.Image] into an [Image].
//
// Samples are read through the interface's RGBA method, which reports 16-bit
// alpha-premultiplied values, and the alpha channel is then discarded. Premultiplied
// is what gets kept: compositing a partly transparent source against an assumed
// background is a decision this package has no basis to make, and for the fully
// opaque images the pipeline actually handles the two are identical.
//
// The source's bounds origin is normalised away, so a sub-image starting at (100,50)
// converts to an Image indexed from (0,0).
//
// A view produced by [Image.StdImage] round-trips exactly, including samples outside
// [0,1], because [RGBFloatModel] recognises its own colour type.
func FromStdImage(src image.Image) (*Image, error) {
	if src == nil {
		return nil, fmt.Errorf("%w: nil image.Image", ErrInvalidImage)
	}
	b := src.Bounds()
	im, err := NewChecked(b.Dx(), b.Dy())
	if err != nil {
		return nil, fmt.Errorf("converting a %v image: %w", b, err)
	}
	if !im.valid() {
		return im, nil // legitimately empty
	}
	const inv = 1.0 / 0xffff
	ParallelRows(im.H, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			for x := range im.W {
				i := im.idx(x, y)
				// The fast path matters: it keeps a StdView round trip exact and
				// skips two conversions per sample on the common case where the
				// source is one of ours.
				if f, ok := src.At(b.Min.X+x, b.Min.Y+y).(RGBFloat); ok {
					im.Pix[i], im.Pix[i+1], im.Pix[i+2] = f.R, f.G, f.B
					continue
				}
				r, g, bl, _ := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
				im.Pix[i] = float32(float64(r) * inv)
				im.Pix[i+1] = float32(float64(g) * inv)
				im.Pix[i+2] = float32(float64(bl) * inv)
			}
		}
	})
	return im, nil
}
