package arw2uhdr_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	stdcolor "image/color"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/invis/arw2uhdr"
)

// The tests in this file cover the parts of the public API that review findings A6 and A10
// added: the Image type's invariant, and the reader/writer entry point. Both were reported
// as gaps rather than bugs, so neither has a "before" failure to reproduce — what they need
// instead is a check that the new surface does what its documentation claims, because a
// documented promise nothing tests is the same thing the review found the first time.

// --- A10: paths are not the only way in -------------------------------------------------

// streamsConverter builds the same synthetic pipeline the path-based tests use.
func streamsConverter() *arw2uhdr.Converter {
	o := arw2uhdr.DefaultOptions()
	o.Register = false
	c := arw2uhdr.New(o)
	c.Decoder = fakeDecoder{w: 64, h: 48}
	c.Corrector = identityCorrector{}
	return c
}

// TestConvertStreamsMatchesConvert is the only claim that matters for ConvertStreams: it is
// the same pipeline, not a second one. Comparing the bytes rather than checking that the
// output parses is deliberate — a stream path that quietly took a different branch (a
// different base, a skipped stage) would still produce a valid Ultra HDR file.
func TestConvertStreamsMatchesConvert(t *testing.T) {
	dir := t.TempDir()
	jpgPath := filepath.Join(dir, "in.jpg")
	outPath := filepath.Join(dir, "out.jpg")
	writeTinyJPEG(t, jpgPath, 64, 48)

	// The fake decoder ignores the ARW's contents, but ConvertStreams has to spill the
	// reader to a file for LibRaw's sake, so give it something to spill.
	arwPath := filepath.Join(dir, "in.arw")
	if err := os.WriteFile(arwPath, []byte("not really an arw"), 0o600); err != nil {
		t.Fatal(err)
	}

	pathRes, err := streamsConverter().Convert(context.Background(), arw2uhdr.Input{
		ARW: arwPath, JPEG: jpgPath, Output: outPath,
	})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	viaPath, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}

	arwR, err := os.Open(arwPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = arwR.Close() }()
	jpgR, err := os.Open(jpgPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = jpgR.Close() }()

	var buf bytes.Buffer
	streamRes, err := streamsConverter().ConvertStreams(context.Background(), arw2uhdr.Streams{
		ARW: arwR, JPEG: jpgR, Output: &buf, Name: "pair",
	})
	if err != nil {
		t.Fatalf("ConvertStreams: %v", err)
	}

	if len(viaPath) == 0 {
		t.Fatal("Convert wrote an empty file, so comparing the two would pass vacuously")
	}
	if !bytes.Equal(viaPath, buf.Bytes()) {
		t.Errorf("ConvertStreams produced %d bytes, Convert produced %d, and they differ: "+
			"the two entry points are not running the same pipeline",
			buf.Len(), len(viaPath))
	}
	if streamRes.Width != pathRes.Width || streamRes.Height != pathRes.Height {
		t.Errorf("stream result %dx%d, path result %dx%d",
			streamRes.Width, streamRes.Height, pathRes.Width, pathRes.Height)
	}
	if streamRes.Output != "pair" {
		t.Errorf("Result.Output = %q, want the Streams.Name label %q", streamRes.Output, "pair")
	}
}

// TestConvertStreamsRejectsMissingHalves pins the diagnosis, not just the refusal. A nil
// writer used to be the sort of thing that surfaced as a nil-pointer panic three stages
// later; the requirement here is a StageInput error before any work is done.
func TestConvertStreamsRejectsMissingHalves(t *testing.T) {
	dir := t.TempDir()
	jpgPath := filepath.Join(dir, "in.jpg")
	writeTinyJPEG(t, jpgPath, 16, 16)

	open := func() *os.File {
		f, err := os.Open(jpgPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}

	for _, tc := range []struct {
		name string
		s    arw2uhdr.Streams
	}{
		{"no arw", arw2uhdr.Streams{JPEG: open(), Output: &bytes.Buffer{}}},
		{"no jpeg", arw2uhdr.Streams{ARW: open(), Output: &bytes.Buffer{}}},
		{"no output", arw2uhdr.Streams{ARW: open(), JPEG: open()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := streamsConverter().ConvertStreams(context.Background(), tc.s)
			var se *arw2uhdr.StageError
			if !errors.As(err, &se) {
				t.Fatalf("got %v (%T), want a StageError", err, err)
			}
			if se.Stage != arw2uhdr.StageInput {
				t.Errorf("stage = %q, want %q", se.Stage, arw2uhdr.StageInput)
			}
		})
	}
}

// TestZeroConverterIsDiagnosedNotPanicked is review finding A11's half of A10: the zero
// Converter used to dereference a nil stage. Both entry points must name the missing stage.
func TestZeroConverterIsDiagnosedNotPanicked(t *testing.T) {
	dir := t.TempDir()
	jpgPath := filepath.Join(dir, "in.jpg")
	writeTinyJPEG(t, jpgPath, 16, 16)

	var zero arw2uhdr.Converter
	_, err := zero.Convert(context.Background(), arw2uhdr.Input{
		ARW: "x.arw", JPEG: jpgPath, Output: filepath.Join(dir, "o.jpg"),
	})
	if !errors.Is(err, arw2uhdr.ErrNoStage) {
		t.Errorf("Convert on the zero Converter: got %v, want ErrNoStage", err)
	}
	_, err = zero.ConvertStreams(context.Background(), arw2uhdr.Streams{
		ARW: bytes.NewReader(nil), JPEG: bytes.NewReader(nil), Output: &bytes.Buffer{},
	})
	if !errors.Is(err, arw2uhdr.ErrNoStage) {
		t.Errorf("ConvertStreams on the zero Converter: got %v, want ErrNoStage", err)
	}
}

// --- A11: one Converter, many goroutines ------------------------------------------------

// TestConverterIsSafeForConcurrentUse pins the guarantee the package doc makes and batch
// mode spends: batch shares one Converter across a worker pool sized from the core count, so
// a stage holding per-conversion state on its receiver would not fail — it would silently
// render one worker's frame with another worker's numbers. Until this test, nothing in the
// suite ran two conversions at once, and the claim was documentation only.
//
// Registration stays on, as it is by default, because [arw2uhdr.SceneRegistrar] is the
// interface most easily implemented by mutating the receiver rather than returning a copy,
// and that mistake is invisible unless two goroutines specialise the same stage at once.
// The reference rendition is taken sequentially first so the parallel runs are compared
// against known-good bytes: eight goroutines agreeing only with each other would also be
// satisfied by eight goroutines sharing one corrupted intermediate.
func TestConverterIsSafeForConcurrentUse(t *testing.T) {
	const workers = 8
	dir := t.TempDir()
	jpgPath := filepath.Join(dir, "in.jpg")
	writeTinyJPEG(t, jpgPath, 64, 48)

	o := arw2uhdr.DefaultOptions()
	// The estimator's default 1400px working width would upscale this 64x48 frame by 20x and
	// spend ~0.6s per conversion doing it, which is 20s of test under -race. Estimating at the
	// frame's own size keeps the same stage and the same ForScene copy on the same code path,
	// and the affine it fits is irrelevant here — only that nine runs agree on it.
	o.RegisterTuning = arw2uhdr.RegisterTuning{WorkWidth: 64, Patch: 8, SearchRad: 2, GridX: 4, GridY: 3}
	conv := arw2uhdr.New(o)
	conv.Decoder = fakeDecoder{w: 64, h: 48}
	conv.Corrector = identityCorrector{}

	run := func(out string) ([]byte, error) {
		if _, err := conv.Convert(context.Background(), arw2uhdr.Input{
			ARW: "unused.arw", JPEG: jpgPath, Output: out,
		}); err != nil {
			return nil, err
		}
		return os.ReadFile(out)
	}

	want, err := run(filepath.Join(dir, "reference.jpg"))
	if err != nil {
		t.Fatalf("the sequential reference conversion failed: %v", err)
	}
	if len(want) == 0 {
		t.Fatal("the reference conversion wrote nothing, so comparing against it would pass vacuously")
	}

	got, errs := make([][]byte, workers), make([]error, workers)
	// The goroutines wait on a closed channel rather than starting as they are spawned, so
	// the conversions overlap instead of the first finishing while the eighth is still being
	// created — a 64x48 frame converts in single-digit milliseconds.
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got[i], errs[i] = run(filepath.Join(dir, fmt.Sprintf("out%d.jpg", i)))
		}()
	}
	close(start)
	wg.Wait()

	for i := range workers {
		if errs[i] != nil {
			t.Errorf("goroutine %d: Convert: %v", i, errs[i])
			continue
		}
		if !bytes.Equal(got[i], want) {
			t.Errorf("goroutine %d wrote %d bytes against the sequential run's %d and they "+
				"differ: a shared stage carried state from one conversion into another",
				i, len(got[i]), len(want))
		}
	}
}

// --- A6: the Image invariant is enforced, not just written down -------------------------

func TestNewImageRefusesToBuildAMalformedImage(t *testing.T) {
	for _, tc := range []struct{ w, h int }{{-1, 4}, {4, -1}, {-1, -1}} {
		if im, err := arw2uhdr.NewImage(tc.w, tc.h); !errors.Is(err, arw2uhdr.ErrInvalidImage) {
			t.Errorf("NewImage(%d,%d) = %v, %v; want ErrInvalidImage", tc.w, tc.h, im, err)
		}
	}
	// Zero is a size, not a mistake: an empty crop is a legitimate result.
	im, err := arw2uhdr.NewImage(0, 0)
	if err != nil {
		t.Errorf("NewImage(0,0): %v, want an empty image", err)
	} else if err := im.Validate(); err != nil {
		t.Errorf("NewImage(0,0).Validate(): %v", err)
	}
	im, err = arw2uhdr.NewImage(3, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(im.Pix) != 3*2*3 {
		t.Errorf("NewImage(3,2) has %d samples, want %d — the documented invariant is "+
			"len(Pix) == W*H*3", len(im.Pix), 3*2*3)
	}
}

func TestValidateNamesWhatIsWrong(t *testing.T) {
	for _, tc := range []struct {
		name string
		im   *arw2uhdr.Image
	}{
		{"nil", nil},
		{"short buffer", &arw2uhdr.Image{W: 4, H: 4, Pix: make([]float32, 4*4*3-1)}},
		{"long buffer", &arw2uhdr.Image{W: 4, H: 4, Pix: make([]float32, 4*4*3+1)}},
		{"negative width", &arw2uhdr.Image{W: -1, H: 4, Pix: nil}},
		{"nil buffer with area", &arw2uhdr.Image{W: 4, H: 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.im.Validate()
			if !errors.Is(err, arw2uhdr.ErrInvalidImage) {
				t.Fatalf("Validate() = %v, want ErrInvalidImage", err)
			}
			if err.Error() == "" {
				t.Error("Validate returned an empty message; the point of the type is that " +
					"a bad image is diagnosed by name rather than by stack trace")
			}
		})
	}
	good := &arw2uhdr.Image{W: 2, H: 2, Pix: make([]float32, 12)}
	if err := good.Validate(); err != nil {
		t.Errorf("a well-formed image failed Validate: %v", err)
	}
}

// TestAtAndSetClampInsteadOfPanicking is the specific A6 failure: five of seven malformed
// custom stages panicked. Reading outside the frame is a border condition every resampler
// hits, so it clamps; writing outside it is a caller error that must not corrupt memory.
func TestAtAndSetClampInsteadOfPanicking(t *testing.T) {
	im, err := arw2uhdr.NewImage(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	im.Set(0, 0, 1, 2, 3)
	for _, p := range [][2]int{{-5, -5}, {0, -1}, {-1, 0}} {
		if r, g, b := im.At(p[0], p[1]); r != 1 || g != 2 || b != 3 {
			t.Errorf("At%v = (%v,%v,%v), want the clamped border pixel (1,2,3)", p, r, g, b)
		}
	}
	im.Set(99, 99, 7, 7, 7) // must be a no-op, not a panic or an out-of-range write
	for i, v := range im.Pix {
		want := []float32{1, 2, 3}
		if i < 3 && v != want[i] {
			t.Errorf("Pix[%d] = %v after an out-of-range Set, want %v", i, v, want[i])
		}
		if i >= 3 && v != 0 {
			t.Errorf("Pix[%d] = %v after an out-of-range Set, want 0", i, v)
		}
	}
	// A malformed image reads as black rather than panicking, so a stage that hands one
	// downstream fails validation rather than taking the process with it.
	bad := &arw2uhdr.Image{W: 4, H: 4, Pix: nil}
	if r, g, b := bad.At(1, 1); r != 0 || g != 0 || b != 0 {
		t.Errorf("At on a malformed image = (%v,%v,%v), want black", r, g, b)
	}
	var nilIm *arw2uhdr.Image
	if r, g, b := nilIm.At(0, 0); r != 0 || g != 0 || b != 0 {
		t.Errorf("At on a nil image = (%v,%v,%v), want black", r, g, b)
	}
	if nilIm.Clone() != nil {
		t.Error("Clone of a nil image is not nil")
	}
}

// TestStdImageBridgeRoundTrips covers both directions of the image.Image bridge, which is
// the thing that makes an Image usable with the standard library at all.
func TestStdImageBridgeRoundTrips(t *testing.T) {
	if _, err := arw2uhdr.NewImageFromStd(nil); !errors.Is(err, arw2uhdr.ErrInvalidImage) {
		t.Errorf("NewImageFromStd(nil) = %v, want ErrInvalidImage", err)
	}
	src := image.NewRGBA(image.Rect(0, 0, 3, 2))
	for y := range 2 {
		for x := range 3 {
			src.Set(x, y, stdcolor.RGBA{R: uint8(x * 60), G: uint8(y * 90), B: 128, A: 255})
		}
	}
	im, err := arw2uhdr.NewImageFromStd(src)
	if err != nil {
		t.Fatal(err)
	}
	if im.W != 3 || im.H != 2 {
		t.Fatalf("NewImageFromStd gave %dx%d, want 3x2", im.W, im.H)
	}
	if err := im.Validate(); err != nil {
		t.Fatalf("NewImageFromStd produced an invalid image: %v", err)
	}
	// Samples arrive as the source encodes them: RGBA's 8-bit codes scaled to [0,1], with
	// no transfer function applied. Checking that explicitly is the point — the doc says
	// so, and a future "helpful" linearisation here would silently double-apply sRGB.
	if r, _, _ := im.At(2, 0); math.Abs(float64(r)-120.0/255.0) > 1e-6 {
		t.Errorf("At(2,0).r = %v, want %v (the source code, unlinearized)", r, 120.0/255.0)
	}
	back := im.StdImage()
	if got := back.Bounds(); got != image.Rect(0, 0, 3, 2) {
		t.Errorf("StdImage().Bounds() = %v, want 0,0-3,2", got)
	}
	r, g, b, a := back.At(2, 0).RGBA()
	if a != 0xffff {
		t.Errorf("StdImage alpha = %d, want opaque", a)
	}
	// 8-bit in, 16-bit out of RGBA(): 120 -> 120*257. One code of slack absorbs rounding.
	for _, c := range []struct {
		name     string
		got      uint32
		wantCode uint32
	}{{"r", r, 120}, {"g", g, 0}, {"b", b, 128}} {
		want := c.wantCode * 257
		if d := int64(c.got) - int64(want); d > 257 || d < -257 {
			t.Errorf("StdImage().At(2,0).%s = %d, want ~%d", c.name, c.got, want)
		}
	}
}

// TestCloneAndResizeAreIndependentBuffers pins the aliasing question the exported Pix field
// raises: these return copies, so a caller mutating the result cannot reach back into the
// pipeline's image.
func TestCloneAndResizeAreIndependentBuffers(t *testing.T) {
	im, err := arw2uhdr.NewImage(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	im.Set(0, 0, 0.5, 0.5, 0.5)
	cl := im.Clone()
	cl.Set(0, 0, 9, 9, 9)
	if r, _, _ := im.At(0, 0); r != 0.5 {
		t.Errorf("mutating the clone changed the original: At(0,0).r = %v, want 0.5", r)
	}
	rs := im.Resize(2, 2)
	if err := rs.Validate(); err != nil {
		t.Fatalf("Resize produced an invalid image: %v", err)
	}
	if rs.W != 2 || rs.H != 2 {
		t.Errorf("Resize gave %dx%d, want 2x2", rs.W, rs.H)
	}
	rs.Set(0, 0, 9, 9, 9)
	if r, _, _ := im.At(0, 0); r != 0.5 {
		t.Errorf("mutating the resize changed the original: At(0,0).r = %v, want 0.5", r)
	}
	// A non-positive target is a caller error, and what the doc promises is an empty image
	// rather than nil or a panic — nil would push the mistake into the next stage's
	// dereference, which is exactly the A6 failure mode. It must still satisfy the invariant.
	empty := im.Resize(0, 4)
	if empty == nil {
		t.Fatal("Resize(0,4) = nil, want an empty image")
	}
	if err := empty.Validate(); err != nil {
		t.Errorf("Resize(0,4) broke the invariant: %v", err)
	}
	if empty.W != 0 || len(empty.Pix) != 0 {
		t.Errorf("Resize(0,4) = %dx%d with %d samples, want an empty image",
			empty.W, empty.H, len(empty.Pix))
	}
}
