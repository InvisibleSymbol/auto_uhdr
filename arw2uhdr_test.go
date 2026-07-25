package arw2uhdr_test

import (
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// fakeDecoder returns a synthetic scene-linear image, standing in for LibRaw so the
// orchestration can be tested without a real ARW / cgo.
type fakeDecoder struct{ w, h int }

func (d fakeDecoder) Decode(_ context.Context, _ string) (*arw2uhdr.Image, *arw2uhdr.RawMeta, error) {
	im := &arw2uhdr.Image{W: d.w, H: d.h, Pix: make([]float32, d.w*d.h*3)}
	for i := range im.Pix {
		im.Pix[i] = 0.6
	}
	return im, &arw2uhdr.RawMeta{Model: "FAKE", Width: d.w, Height: d.h}, nil
}

// identityCorrector passes the image through untouched (no ARW read).
type identityCorrector struct{}

func (identityCorrector) Correct(_ context.Context, img *arw2uhdr.Image, _ string) (*arw2uhdr.Image, error) {
	return img, nil
}

// failingDecoder always errors, to exercise stage-error wrapping.
type failingDecoder struct{}

func (failingDecoder) Decode(context.Context, string) (*arw2uhdr.Image, *arw2uhdr.RawMeta, error) {
	return nil, nil, errors.New("boom")
}

func writeTinyJPEG(t *testing.T, path string, w, h int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x * 8 % 256), uint8(y * 8 % 256), 200, 255})
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatal(err)
	}
}

func TestConverterWithFakeStagesProducesValidUltraHDR(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	out := filepath.Join(dir, "out.jpg")
	writeTinyJPEG(t, jpg, 64, 48)

	opts := arw2uhdr.DefaultOptions()
	opts.Register = false // skip registration on the synthetic pair
	conv := arw2uhdr.New(opts)
	conv.Decoder = fakeDecoder{w: 40, h: 30} // resized to the JPEG grid internally
	conv.Corrector = identityCorrector{}     // no ARW metadata needed

	res, err := conv.Convert(context.Background(), arw2uhdr.Input{ARW: "unused.arw", JPEG: jpg, Output: out})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if res.Width != 64 || res.Height != 48 {
		t.Errorf("result dims %dx%d, want 64x48", res.Width, res.Height)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := ultrahdr.Verify(data); err != nil {
		t.Errorf("output is not a valid Ultra HDR: %v", err)
	}
}

func TestConvertWrapsStageError(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	writeTinyJPEG(t, jpg, 16, 16)

	conv := arw2uhdr.New(arw2uhdr.DefaultOptions())
	conv.Decoder = failingDecoder{}
	_, err := conv.Convert(context.Background(), arw2uhdr.Input{ARW: "x.arw", JPEG: jpg, Output: filepath.Join(dir, "o.jpg")})

	var se *arw2uhdr.StageError
	if !errors.As(err, &se) {
		t.Fatalf("expected a StageError, got %T (%v)", err, err)
	}
	if se.Stage != arw2uhdr.StageDecode {
		t.Errorf("stage = %q, want decode", se.Stage)
	}
}

// TestLensCorrectorReportsMissingProfileDistinctly pins a formatting bug that reached users: the
// corrector branched on `err != nil || !cp.HasDistortion` and then wrapped err with %w, so the
// second arm — an ARW that parses fine but carries no distortion data — rendered the literal
// "embedded lens params unavailable: %!w(<nil>)". Verified pre-fix.
func TestLensCorrectorReportsMissingProfileDistinctly(t *testing.T) {
	dir := t.TempDir()
	noDistortion := filepath.Join(dir, "nodist.arw")
	if err := os.WriteFile(noDistortion, minimalARW(), 0o644); err != nil {
		t.Fatal(err)
	}
	c := arw2uhdr.NewEmbeddedLensCorrector(arw2uhdr.DefaultOptions())
	img := &arw2uhdr.Image{W: 2, H: 2, Pix: make([]float32, 12)}

	_, err := c.Correct(context.Background(), img, noDistortion)
	if err == nil {
		t.Fatal("an ARW with no distortion parameters must be an error")
	}
	if !errors.Is(err, arw2uhdr.ErrNoLensProfile) {
		t.Errorf("err = %v, want ErrNoLensProfile", err)
	}
	if strings.Contains(err.Error(), "%!") {
		t.Errorf("error message contains a formatting artifact: %q", err.Error())
	}

	// The other arm — an unreadable file — must still wrap the underlying cause.
	_, err = c.Correct(context.Background(), img, filepath.Join(dir, "missing.arw"))
	if err == nil {
		t.Fatal("an unreadable ARW must be an error")
	}
	if errors.Is(err, arw2uhdr.ErrNoLensProfile) {
		t.Errorf("a read failure was reported as a missing profile: %v", err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("err = %v, want it to wrap os.ErrNotExist", err)
	}
	if strings.Contains(err.Error(), "%!") {
		t.Errorf("error message contains a formatting artifact: %q", err.Error())
	}
}

// minimalARW builds the smallest TIFF the Sony parser accepts: IFD0 with a SubIFDs pointer to an
// empty sub-IFD. It parses without error and yields no distortion parameters, which is exactly
// the branch that used to print %!w(<nil>).
func minimalARW() []byte {
	b := make([]byte, 32)
	copy(b[0:], "II")
	binary.LittleEndian.PutUint16(b[2:], 42)
	binary.LittleEndian.PutUint32(b[4:], 8)       // IFD0 offset
	binary.LittleEndian.PutUint16(b[8:], 1)       // one entry
	binary.LittleEndian.PutUint16(b[10:], 0x014a) // SubIFDs
	binary.LittleEndian.PutUint16(b[12:], 4)      // LONG
	binary.LittleEndian.PutUint32(b[14:], 1)      // count
	binary.LittleEndian.PutUint32(b[18:], 26)     // -> sub-IFD at 26
	binary.LittleEndian.PutUint32(b[22:], 0)      // no next IFD
	binary.LittleEndian.PutUint16(b[26:], 0)      // sub-IFD: no entries
	binary.LittleEndian.PutUint32(b[28:], 0)
	return b
}

// TestRendererRejectsMismatchedInputsInsteadOfCrashing covers the library seam the review flagged:
// a caller wiring its own stages can hand the renderer a RAW that does not match the SDR. That
// used to index out of range inside an imaging.ParallelBands worker, which no recover() can catch
// — the host process died. It must be an ordinary error now.
func TestRendererRejectsMismatchedInputsInsteadOfCrashing(t *testing.T) {
	r := arw2uhdr.NewRawBoostRenderer(arw2uhdr.DefaultOptions())
	white := func(w, h int) *arw2uhdr.Image {
		im := &arw2uhdr.Image{W: w, H: h, Pix: make([]float32, w*h*3)}
		for i := range im.Pix {
			im.Pix[i] = 1.0 // outside the anchor window, so the read happens in the parallel loop
		}
		return im
	}
	for _, c := range []struct{ sw, sh, rw, rh int }{{64, 64, 32, 32}, {32, 32, 64, 64}} {
		hdr, err := r.Render(context.Background(), white(c.sw, c.sh), white(c.rw, c.rh))
		if err == nil {
			t.Errorf("%dx%d sdr with %dx%d raw returned no error (hdr=%v)", c.sw, c.sh, c.rw, c.rh, hdr)
		}
		if hdr != nil {
			t.Errorf("%dx%d sdr with %dx%d raw returned an image alongside the error", c.sw, c.sh, c.rw, c.rh)
		}
	}
}

func TestConvertHonoursCancellation(t *testing.T) {
	dir := t.TempDir()
	jpg := filepath.Join(dir, "in.jpg")
	writeTinyJPEG(t, jpg, 16, 16)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled

	conv := arw2uhdr.New(arw2uhdr.DefaultOptions())
	conv.Decoder = fakeDecoder{w: 16, h: 16}
	conv.Corrector = identityCorrector{}
	_, err := conv.Convert(ctx, arw2uhdr.Input{ARW: "x.arw", JPEG: jpg, Output: filepath.Join(dir, "o.jpg")})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}
}
