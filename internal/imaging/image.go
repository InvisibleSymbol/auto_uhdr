// Package imaging provides a small float32 RGB image type plus load/save,
// bilinear sampling, and a separable box blur, used by the geometry (warp),
// registration, and HDR stages.
package imaging

import (
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // register the JPEG decoder for LoadImage
	"image/png"
	"math"
	"os"

	"github.com/invis/arw2uhdr/internal/xmath"
)

// Image is an interleaved RGB float32 buffer.
//
// # Invariant
//
// len(Pix) == W*H*3, with W >= 0 and H >= 0. Pix is row-major with three
// consecutive float32 samples per pixel in red, green, blue order, so the sample
// for pixel (x,y) channel c is at Pix[(y*W+x)*3+c]. There is no stride, no padding
// and no alpha channel.
//
// Every constructor in this package establishes that invariant and every method
// preserves it, but Image is a plain struct with exported fields, so code that
// assembles one by hand can break it. [Image.Validate] checks it; the accessors
// degrade to zero values rather than panicking when it does not hold, which keeps a
// malformed image from taking the process down mid-conversion, but that is damage
// control and not a licence to build one.
//
// # Value range
//
// Samples are float32 and deliberately unclamped. Display-referred stages keep them
// in [0,1], but the HDR path carries scene-referred values well above 1.0 and
// intermediate results may go slightly negative after a resampling or matrixing
// step. Nothing here clamps on the caller's behalf; the encode stages do it once, at
// the point where the range actually has to be honoured.
//
// # Colour space
//
// An Image carries no colour space of its own. By convention the pipeline holds
// linear light in the working space (see the color package), not gamma-encoded
// values, from the point of decode onward. [LoadImage] is the exception: it returns
// whatever the file held, still encoded, because it cannot know the space either.
type Image struct {
	W, H int
	Pix  []float32 // len == W*H*3, row-major, RGB
}

// ErrInvalidImage is returned by [Image.Validate] and the checked constructor for
// dimensions or a buffer length that break the [Image] invariant.
var ErrInvalidImage = errors.New("imaging: invalid image")

// pixLen returns the buffer length a w×h image needs, and whether w and h are
// non-negative and small enough for that product to be representable. Overflow
// matters here because a corrupt or attacker-chosen dimension pair is exactly how a
// length check gets bypassed: (1<<31)*(1<<31)*3 wraps to a small positive number.
func pixLen(w, h int) (int, bool) {
	if w < 0 || h < 0 {
		return 0, false
	}
	if w == 0 || h == 0 {
		return 0, true
	}
	if w > math.MaxInt/h {
		return 0, false
	}
	n := w * h
	if n > math.MaxInt/3 {
		return 0, false
	}
	return n * 3, true
}

// Validate reports whether im satisfies the [Image] invariant, describing the first
// violation it finds.
//
// A nil *Image is reported as invalid rather than treated as empty: a nil image is
// almost always a dropped error return, and silently accepting it turns a missing
// stage into a black frame.
func (im *Image) Validate() error {
	if im == nil {
		return fmt.Errorf("%w: nil *Image", ErrInvalidImage)
	}
	if im.W < 0 || im.H < 0 {
		return fmt.Errorf("%w: negative dimensions %dx%d", ErrInvalidImage, im.W, im.H)
	}
	want, ok := pixLen(im.W, im.H)
	if !ok {
		return fmt.Errorf("%w: dimensions %dx%d overflow the pixel count", ErrInvalidImage, im.W, im.H)
	}
	if len(im.Pix) != want {
		return fmt.Errorf("%w: %dx%d needs %d samples, Pix holds %d",
			ErrInvalidImage, im.W, im.H, want, len(im.Pix))
	}
	return nil
}

// valid reports whether im can be indexed: the invariant holds and there is at
// least one pixel. Empty-but-well-formed images answer false, because every caller
// of this is about to index.
func (im *Image) valid() bool {
	if im == nil || im.W <= 0 || im.H <= 0 {
		return false
	}
	want, ok := pixLen(im.W, im.H)
	return ok && len(im.Pix) >= want
}

// New allocates a zeroed w×h image.
//
// Negative dimensions are clamped to zero, so New always returns an image that
// satisfies its own invariant. That is a narrow safety net, not a feature: a
// negative dimension means the caller computed something wrong, and
// [NewChecked] says so instead. It is here because the alternative for
// New(-1,-1) — where w*h*3 is a positive 3 — is an image whose W, H and Pix
// disagree, which then corrupts data far from the mistake.
func New(w, h int) *Image {
	w, h = max(w, 0), max(h, 0)
	n, ok := pixLen(w, h)
	if !ok {
		// Unreachable for any allocation that could succeed anyway: the product
		// overflowed int, so make() of it would fail regardless.
		w, h, n = 0, 0, 0
	}
	return &Image{W: w, H: h, Pix: make([]float32, n)}
}

// NewChecked is [New] with the dimension check made explicit, for the boundaries
// where w and h came from a file header, a command line, or arithmetic on either.
// It reports [ErrInvalidImage] rather than clamping or panicking.
//
// Zero is accepted for either dimension: an empty image is a legitimate result of,
// say, cropping to an empty region, and is distinct from a nonsensical one.
func NewChecked(w, h int) (*Image, error) {
	n, ok := pixLen(w, h)
	if !ok {
		return nil, fmt.Errorf("%w: cannot allocate %dx%d", ErrInvalidImage, w, h)
	}
	return &Image{W: w, H: h, Pix: make([]float32, n)}, nil
}

// Clone returns a deep copy of im. A nil receiver clones to nil; a receiver whose
// Pix is the wrong length is repaired, being truncated or zero-filled to the length
// its dimensions call for.
func (im *Image) Clone() *Image {
	if im == nil {
		return nil
	}
	cp := New(im.W, im.H)
	copy(cp.Pix, im.Pix)
	return cp
}

func (im *Image) idx(x, y int) int { return (y*im.W + x) * 3 }

// Set writes the RGB triple at (x,y). Out-of-range coordinates are ignored, as are
// writes to an image that does not satisfy the [Image] invariant.
func (im *Image) Set(x, y int, r, g, b float32) {
	if !im.valid() || x < 0 || y < 0 || x >= im.W || y >= im.H {
		return
	}
	i := im.idx(x, y)
	im.Pix[i], im.Pix[i+1], im.Pix[i+2] = r, g, b
}

// At returns the RGB triple at (x,y), clamping the coordinates to the border.
//
// An empty, nil or malformed image reads as black everywhere. Border clamping has
// no meaning without a border, and the alternative is an index-out-of-range panic
// inside a worker goroutine, which is a far worse thing to hand a caller than a
// black frame they can see.
func (im *Image) At(x, y int) (r, g, b float32) {
	if !im.valid() {
		return 0, 0, 0
	}
	x = xmath.Clamp(x, 0, im.W-1)
	y = xmath.Clamp(y, 0, im.H-1)
	i := im.idx(x, y)
	return im.Pix[i], im.Pix[i+1], im.Pix[i+2]
}

// SampleBilinear samples with border clamping. fx,fy are in pixel coordinates.
// A NaN coordinate, or an empty or malformed image, samples as black.
func (im *Image) SampleBilinear(fx, fy float64) (r, g, b float32) {
	if !im.valid() || math.IsNaN(fx) || math.IsNaN(fy) {
		return 0, 0, 0
	}
	fx = xmath.Clamp(fx, 0, float64(im.W-1))
	fy = xmath.Clamp(fy, 0, float64(im.H-1))
	x0, y0 := int(fx), int(fy)
	x1, y1 := min(x0+1, im.W-1), min(y0+1, im.H-1)
	tx := float32(fx - float64(x0))
	ty := float32(fy - float64(y0))
	r00, g00, b00 := im.At(x0, y0)
	r10, g10, b10 := im.At(x1, y0)
	r01, g01, b01 := im.At(x0, y1)
	r11, g11, b11 := im.At(x1, y1)
	r = xmath.Lerp(xmath.Lerp(r00, r10, tx), xmath.Lerp(r01, r11, tx), ty)
	g = xmath.Lerp(xmath.Lerp(g00, g10, tx), xmath.Lerp(g01, g11, tx), ty)
	b = xmath.Lerp(xmath.Lerp(b00, b10, tx), xmath.Lerp(b01, b11, tx), ty)
	return
}

// Resize returns a bilinearly-resampled copy at (nw,nh).
//
// A non-positive target size yields an empty image, and resampling an empty or
// malformed source yields a black image of the requested size — both instead of a
// divide by zero or an out-of-range index in a worker goroutine.
func (im *Image) Resize(nw, nh int) *Image {
	dst := New(nw, nh)
	if !dst.valid() || !im.valid() {
		return dst
	}
	sx := float64(im.W) / float64(nw)
	sy := float64(im.H) / float64(nh)
	ParallelRows(nh, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			fy := (float64(y)+0.5)*sy - 0.5
			for x := range nw {
				fx := (float64(x)+0.5)*sx - 0.5
				r, g, b := im.SampleBilinear(fx, fy)
				dst.Set(x, y, r, g, b)
			}
		}
	})
	return dst
}

// BoxBlurF applies an iterated separable box blur to a single-channel float
// plane (an iter-fold box ≈ Gaussian). Edges clamp. The input is not modified;
// a new slice is returned. Both passes run across cores.
//
// If w and h do not describe src — negative, or a product that does not fit in it —
// the input is returned copied and unblurred rather than indexed out of range.
func BoxBlurF(src []float64, w, h, radius, iter int) []float64 {
	buf := make([]float64, len(src))
	copy(buf, src)
	if radius < 1 || iter < 1 {
		return buf
	}
	if w <= 0 || h <= 0 || w > math.MaxInt/h || w*h > len(src) {
		return buf
	}
	tmp := make([]float64, w*h)
	win := float64(2*radius + 1)
	for range iter {
		// horizontal pass: rows are independent
		ParallelRows(h, func(y0, y1 int) {
			for y := y0; y < y1; y++ {
				row := y * w
				var sum float64
				for x := -radius; x <= radius; x++ {
					sum += buf[row+xmath.Clamp(x, 0, w-1)]
				}
				for x := range w {
					tmp[row+x] = sum / win
					sum += buf[row+xmath.Clamp(x+radius+1, 0, w-1)] - buf[row+xmath.Clamp(x-radius, 0, w-1)]
				}
			}
		})
		// vertical pass: columns are independent
		ParallelBands(w, func(x0, x1 int) {
			for x := x0; x < x1; x++ {
				var sum float64
				for y := -radius; y <= radius; y++ {
					sum += tmp[xmath.Clamp(y, 0, h-1)*w+x]
				}
				for y := range h {
					buf[y*w+x] = sum / win
					sum += tmp[xmath.Clamp(y+radius+1, 0, h-1)*w+x] - tmp[xmath.Clamp(y-radius, 0, h-1)*w+x]
				}
			}
		})
	}
	return buf
}

// LoadImage decodes any Go-supported image (PNG/JPEG) into a float32 RGB Image,
// reading 8- or 16-bit sources via the image.Image interface (normalized to [0,1]).
//
// The samples come back exactly as the file stored them, which for a JPEG or a
// typical PNG means gamma-encoded, not linear. Nothing here can tell which colour
// space that encoding belongs to, either: image.Decode discards the ICC profile.
// Callers that care must identify the space themselves — the icc package reads the
// profile and the EXIF tags out of the same file — and linearise with the color
// package rather than assuming sRGB.
func LoadImage(path string) (*Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only: nothing to flush, nothing to report
	src, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	return FromStdImage(src)
}

// SavePNG8 writes an 8-bit PNG (values clamped to [0,1]).
//
// It refuses a malformed image rather than writing a file from a buffer whose
// length disagrees with its dimensions.
func (im *Image) SavePNG8(path string) error {
	if err := im.Validate(); err != nil {
		return err
	}
	out := image.NewRGBA(image.Rect(0, 0, im.W, im.H))
	to8 := func(v float32) uint8 { return uint8(xmath.Clamp01(v)*255 + 0.5) }
	for y := range im.H {
		for x := range im.W {
			i := im.idx(x, y)
			o := (y*im.W + x) * 4
			out.Pix[o] = to8(im.Pix[i])
			out.Pix[o+1] = to8(im.Pix[i+1])
			out.Pix[o+2] = to8(im.Pix[i+2])
			out.Pix[o+3] = 255
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	// Close is part of the write on this path — a deferred, discarded Close can drop
	// an ENOSPC/EIO that only surfaces at flush time and report a truncated file as a
	// success. Report whichever failure happened first.
	if err := png.Encode(f, out); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
