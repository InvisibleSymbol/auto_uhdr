//go:build cgo

// The LibRaw-backed implementation of Decode. Everything in this package that is not
// cgo lives in raw.go and builds without a C toolchain; decode_nocgo.go is the
// stand-in for this file when cgo is off. See the package doc.

package raw

/*
#cgo pkg-config: libraw_r
#include <libraw/libraw.h>
#include <stdlib.h>
*/
import "C"

import (
	"errors"
	"fmt"
	"math"
	"unsafe"

	"github.com/invis/arw2uhdr/internal/imaging"
)

// Decode develops the raw at path into a float32 RGB image.
//
// With Opts.Linear the pixels are scene-linear (needed for HDR/gain-map math);
// otherwise they carry LibRaw's default display gamma (handy for previews/geometry
// checks). The heavy LibRaw calls are not interruptible; cancellation is handled by
// the orchestrator at stage boundaries.
func Decode(path string, o Opts) (*imaging.Image, *Meta, error) {
	lr := C.libraw_init(0)
	if lr == nil {
		return nil, nil, errors.New("libraw_init failed")
	}
	defer C.libraw_close(lr)

	lr.params.output_bps = 16
	lr.params.no_auto_bright = 1
	if o.Linear {
		lr.params.gamm[0] = C.double(1.0)
		lr.params.gamm[1] = C.double(1.0)
	}
	if o.UseCameraWB {
		lr.params.use_camera_wb = 1
	}
	lr.params.output_color = C.int(o.OutputColor)
	lr.params.user_qual = C.int(o.Demosaic)
	lr.params.highlight = C.int(o.Highlight)
	lr.params.user_flip = C.int(o.Flip) // 0 = keep sensor-native orientation (match the JPEG)
	if o.HalfSize {
		lr.params.half_size = 1
	}
	if o.NoAutoScale {
		lr.params.no_auto_scale = 1
	}

	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))

	if rc := C.libraw_open_file(lr, cpath); rc != 0 {
		return nil, nil, fmt.Errorf("open_file: %s", strerr(rc))
	}
	if rc := C.libraw_unpack(lr); rc != 0 {
		return nil, nil, fmt.Errorf("unpack: %s", strerr(rc))
	}

	// Read the geometry now: dcraw_process shrinks sizes.width/height for a half-size
	// decode, so this is the last point at which they are the full-resolution frame
	// the raw_inset_crops rectangle has to be related to.
	geom := frameGeom{
		RawW:  int(lr.sizes.raw_width),
		RawH:  int(lr.sizes.raw_height),
		Left:  int(lr.sizes.left_margin),
		Top:   int(lr.sizes.top_margin),
		FullW: int(lr.sizes.width),
		FullH: int(lr.sizes.height),
	}
	ic := lr.sizes.raw_inset_crops[0]
	inset := Rect{X: int(ic.cleft), Y: int(ic.ctop), W: int(ic.cwidth), H: int(ic.cheight)}

	if rc := C.libraw_dcraw_process(lr); rc != 0 {
		return nil, nil, fmt.Errorf("dcraw_process: %s", strerr(rc))
	}
	geom.Flip = int(lr.sizes.flip) // dcraw_process overwrites this with user_flip

	var errc C.int
	pi := C.libraw_dcraw_make_mem_image(lr, &errc)
	if pi == nil {
		return nil, nil, fmt.Errorf("make_mem_image: %s", strerr(errc))
	}
	defer C.libraw_dcraw_clear_mem(pi)

	w, h := int(pi.width), int(pi.height)
	colors, bits, n := int(pi.colors), int(pi.bits), int(pi.data_size)
	if colors != 3 {
		return nil, nil, fmt.Errorf("unexpected colors=%d (want 3)", colors)
	}
	if bits != 8 && bits != 16 {
		return nil, nil, fmt.Errorf("unexpected bits=%d", bits)
	}
	if want := w * h * colors * bits / 8; n < want {
		return nil, nil, fmt.Errorf("short image buffer: %d bytes for %dx%d@%d (want %d)", n, w, h, bits, want)
	}
	geom.OutW, geom.OutH = w, h
	crop := geom.mapInset(inset)
	// The rectangle to copy out: the inset crop when it is wanted and usable, else
	// the whole decoded frame.
	out := Rect{W: w, H: h}
	applied := o.ApplyInsetCrop && !crop.Empty()
	if applied {
		out = crop
	}

	// Copy the LibRaw-owned buffer into Go memory before we release it.
	// gocritic analyses the cgo-expanded form of this line and misreads it (it reports
	// underef here, and dupSubExpr if the expression is spelled &pi.data instead); both
	// are false positives on the standard cgo flexible-array idiom.
	buf := C.GoBytes(unsafe.Pointer(&pi.data[0]), C.int(n)) //nolint:gocritic // cgo flexible-array member

	im := imaging.New(out.W, out.H)
	row := out.W * 3 // samples per output row; the source stride is w*3
	switch bits {
	case 16:
		const inv = 1.0 / 65535.0
		// interleaved RGB, host byte order (little-endian on amd64)
		for y := range out.H {
			src, dst := ((out.Y+y)*w+out.X)*3*2, y*row
			for i := range row {
				im.Pix[dst+i] = float32(float64(uint16(buf[src+2*i])|uint16(buf[src+2*i+1])<<8) * inv)
			}
		}
	case 8:
		const inv = 1.0 / 255.0
		for y := range out.H {
			src, dst := ((out.Y+y)*w+out.X)*3, y*row
			for i := range row {
				im.Pix[dst+i] = float32(float64(buf[src+i]) * inv)
			}
		}
	}

	meta := &Meta{
		Make:  C.GoString(&lr.idata.make[0]),
		Model: C.GoString(&lr.idata.model[0]),
		Width: out.W, Height: out.H, Bits: bits, Colors: colors,

		FullWidth: w, FullHeight: h,
		InsetCrop:        crop,
		InsetCropApplied: applied,
		LinearLimit:      linearLimit(lr, o.Highlight),
	}
	return im, meta, nil
}

// linearLimit reports the normalized level up to which the develop is exactly linear,
// for the LibRaw handle of a finished dcraw_process.
//
// Only highlight mode 2 moves it off full scale: blend_highlights() rescales the
// chroma of every pixel with a channel above clip = min_c(65535 * pre_mul[c]), so
// that clip is where linearity ends. The integer truncation and the loop bound
// (idata.colors, LibRaw's FORCC) mirror blend_highlights() exactly, and scale_colors
// leaves pre_mul in the state blend_highlights read it in. Modes 0 and 1 pass pixels
// through untouched, and mode >2's recover_highlights() works from a different,
// per-channel threshold, so neither is described by this number.
func linearLimit(lr *C.libraw_data_t, highlight int) float64 {
	nc := int(lr.idata.colors)
	// blend_highlights() returns immediately unless colors is 3 or 4.
	if highlight != 2 || nc < 3 || nc > 4 {
		return 1
	}
	clip := math.MaxInt32
	for c := range nc {
		if v := int(65535 * float32(lr.color.pre_mul[c])); v < clip {
			clip = v
		}
	}
	if clip <= 0 {
		return 0
	}
	return min(float64(clip)/65535, 1)
}

func strerr(rc C.int) string {
	return C.GoString(C.libraw_strerror(rc))
}
