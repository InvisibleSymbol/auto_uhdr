package arw2uhdr_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/invis/arw2uhdr"
)

// Registration became a real stage under review finding A2, and everything that makes it one
// is wiring rather than arithmetic: [arw2uhdr.New] constructs the stage only when
// [arw2uhdr.Options.Register] is set, [arw2uhdr.Converter.Convert] specialises it per frame
// through [arw2uhdr.SceneRegistrar], carries the image it returns forward to the renderer, and
// reports the affine it fitted in the [arw2uhdr.Result]. internal/register's own tests pin the
// estimator's maths; none of them touches any of that. Deleting the entire block from Convert
// leaves every other test in this package green and only makes the conversion faster — the
// stage was 46% of wall clock — which is the regression the tests below exist to catch.

// registrarLog is what the stage saw, held behind a pointer because [arw2uhdr.SceneRegistrar]
// hands the pipeline a COPY of the stage: a fake recording into its own receiver would be
// recording into the value Convert discarded. That copy-rather-than-mutate contract is also
// what makes a Converter safe to share between goroutines, so it is not incidental.
type registrarLog struct {
	calls    int
	scene    arw2uhdr.Scene
	sceneSet bool
	mov      *arw2uhdr.Image // what the pipeline handed in
	out      *arw2uhdr.Image // what this stage handed back
}

// markerRegistrar is a Registrar whose output cannot be mistaken for its input: it ignores mov
// and returns a uniform image at mark, a level fakeDecoder's flat 0.6 never produces. A Convert
// that dropped the returned image and carried the resized raw forward instead would still
// write a structurally valid Ultra HDR file with a plausible gain map, so the samples arriving
// at the next stage are the only place that pass-through regression is visible.
type markerRegistrar struct {
	mark float32
	err  error                 // returned instead of an image, to exercise the stage's error path
	bad  bool                  // return a malformed image, to exercise Convert's validation
	reg  arw2uhdr.Registration // what to claim was fitted
	log  *registrarLog
}

func (r markerRegistrar) ForScene(s arw2uhdr.Scene) arw2uhdr.Registrar {
	r.log.scene, r.log.sceneSet = s, true
	return r
}

func (r markerRegistrar) Register(_ context.Context, ref, mov *arw2uhdr.Image) (*arw2uhdr.Image, arw2uhdr.Registration, error) {
	r.log.calls++
	r.log.mov = mov
	if r.err != nil {
		return nil, arw2uhdr.Registration{}, r.err
	}
	if r.bad {
		// The dimensions are right and the buffer is missing, which is the shape a custom
		// stage gets wrong and which used to reach a worker goroutine as an out-of-range index.
		return &arw2uhdr.Image{W: ref.W, H: ref.H}, r.reg, nil
	}
	out := &arw2uhdr.Image{W: ref.W, H: ref.H, Pix: make([]float32, ref.W*ref.H*3)}
	for i := range out.Pix {
		out.Pix[i] = r.mark
	}
	r.log.out = out
	return out, r.reg, nil
}

// capturingRenderer records the pair Convert handed the render stage and then renders, so the
// handoff can be asserted on directly instead of being inferred from the finished file. It
// implements [arw2uhdr.HDRRenderer] only, so Convert takes the plain Render path and nothing
// about the render stage's own per-frame specialisation is mixed into what is measured here.
type capturingRenderer struct {
	inner  arw2uhdr.HDRRenderer
	gotSDR *arw2uhdr.Image
	gotRaw *arw2uhdr.Image
}

func (r *capturingRenderer) Render(ctx context.Context, sdrLinear, rawLinear *arw2uhdr.Image) (*arw2uhdr.Image, error) {
	r.gotSDR, r.gotRaw = sdrLinear, rawLinear
	return r.inner.Render(ctx, sdrLinear, rawLinear)
}

// runWithRegistrar converts a synthetic pair with reg installed (nil for no stage) and returns
// the Result alongside what the renderer was handed. Options.Register is off and the field is
// set by hand, so what is being measured is the stage the Converter actually holds rather than
// New's decision, which the test above covers separately.
func runWithRegistrar(t *testing.T, reg arw2uhdr.Registrar) (*arw2uhdr.Result, *capturingRenderer, error) {
	t.Helper()
	const W, H = 48, 32
	dir := t.TempDir()
	jpgPath := filepath.Join(dir, "in.jpg")
	writeTinyJPEG(t, jpgPath, W, H)

	o := arw2uhdr.DefaultOptions()
	o.Register = false
	conv := arw2uhdr.New(o)
	conv.Decoder = fakeDecoder{w: W, h: H}
	conv.Corrector = identityCorrector{}
	conv.Registrar = reg
	rend := &capturingRenderer{inner: arw2uhdr.NewRawBoostRenderer(o)}
	conv.Renderer = rend

	res, err := conv.Convert(context.Background(), arw2uhdr.Input{
		ARW: "unused.arw", JPEG: jpgPath, Output: filepath.Join(dir, "out.jpg"),
	})
	return res, rend, err
}

// TestRegistrationIsWiredToTheOptionAndDefaultsOn pins the switch itself. Register is the one
// stage whose off state is the absence of the stage rather than a flag beside it, so this
// branch in New is the entire implementation of --no-register: nothing further downstream
// consults Options.Register, and nothing could disagree with it if it did.
func TestRegistrationIsWiredToTheOptionAndDefaultsOn(t *testing.T) {
	if !arw2uhdr.DefaultOptions().Register {
		t.Error("Options.Register defaults to false; the shipped pipeline registers")
	}
	if c := arw2uhdr.New(arw2uhdr.DefaultOptions()); c.Registrar == nil {
		t.Error("New left Converter.Registrar nil with Options.Register on, so the shipped " +
			"configuration does no registration at all")
	}
	o := arw2uhdr.DefaultOptions()
	o.Register = false
	if c := arw2uhdr.New(o); c.Registrar != nil {
		t.Errorf("New left Converter.Registrar = %T with Options.Register off; the stage's "+
			"absence is the only off switch there is", c.Registrar)
	}
}

// TestRegisteredImageIsWhatReachesTheRenderer is the load-bearing one. Everything else about
// this stage — the Result fields, the error attribution — would keep passing if Convert called
// the registrar for its side effects and then handed the unregistered raw on, which is exactly
// what the pipeline did before A2 made this a stage and exactly what a careless refactor
// restores. The marker level is the only witness.
func TestRegisteredImageIsWhatReachesTheRenderer(t *testing.T) {
	const mark = 0.2
	// A deliberately non-identity affine, so the Result fields cannot pass by looking like
	// identityRegistration()'s 1/1/0/0.
	want := arw2uhdr.Registration{Applied: true, Sx: 1.004, Sy: 0.997, OxFrac: 0.011, OyFrac: -0.006}
	log := &registrarLog{}

	res, rend, err := runWithRegistrar(t, markerRegistrar{mark: mark, reg: want, log: log})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if log.calls != 1 {
		t.Fatalf("the registrar ran %d times, want exactly 1", log.calls)
	}
	if !log.sceneSet {
		t.Error("Convert never called ForScene, so a SceneRegistrar runs with whatever it was " +
			"constructed with and the per-frame facts in Scene never reach it")
	}
	if log.scene.BaseWidth != rend.gotSDR.W || log.scene.BaseHeight != rend.gotSDR.H {
		t.Errorf("ForScene got a Scene describing a %dx%d base, the pipeline is working on %dx%d",
			log.scene.BaseWidth, log.scene.BaseHeight, rend.gotSDR.W, rend.gotSDR.H)
	}
	if log.scene.Raw == nil {
		t.Error("Scene.Raw is nil at the register stage, though Convert documents it as never nil")
	}
	if log.mov == nil || log.mov.Pix[0] == mark {
		t.Fatal("fixture bug: the image handed to the registrar already carries the marker, " +
			"so this test cannot tell the registered image from the unregistered one")
	}

	if rend.gotRaw == nil {
		t.Fatal("the renderer was handed no raw image at all")
	}
	for i, v := range rend.gotRaw.Pix {
		if v != mark {
			t.Fatalf("the renderer's raw sample %d is %v, want the registrar's %v (the "+
				"unregistered image carries %v): Convert ran the stage and then discarded "+
				"its result, so the raw reaching the gain map is unaligned",
				i, v, float32(mark), log.mov.Pix[0])
		}
	}

	if !res.Registered {
		t.Error("Result.Registered is false after the stage ran and reported Applied")
	}
	for _, c := range []struct {
		name     string
		got, exp float64
	}{
		{"RegistrationSx", res.RegistrationSx, want.Sx},
		{"RegistrationSy", res.RegistrationSy, want.Sy},
		{"RegistrationOxFrac", res.RegistrationOxFrac, want.OxFrac},
		{"RegistrationOyFrac", res.RegistrationOyFrac, want.OyFrac},
	} {
		if c.got != c.exp {
			t.Errorf("Result.%s = %v, want the %v the stage fitted", c.name, c.got, c.exp)
		}
	}
}

// TestRegistrarFailureIsAttributedToTheRegisterStage covers both ways this stage can fail the
// conversion. A front end maps [arw2uhdr.Stage] to an exit code, so a registration failure
// reported as anything else — or as a bare error with no stage at all — sends the operator to
// the wrong half of the pipeline.
func TestRegistrarFailureIsAttributedToTheRegisterStage(t *testing.T) {
	estimatorGaveUp := errors.New("estimator gave up")
	for _, tc := range []struct {
		name string
		reg  markerRegistrar
		is   error
	}{
		{"stage returns an error", markerRegistrar{err: estimatorGaveUp, log: &registrarLog{}}, estimatorGaveUp},
		{"stage returns a malformed image", markerRegistrar{bad: true, log: &registrarLog{}}, arw2uhdr.ErrInvalidImage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := runWithRegistrar(t, tc.reg)
			var se *arw2uhdr.StageError
			if !errors.As(err, &se) {
				t.Fatalf("Convert() = (%v, %v), want a StageError", res, err)
			}
			if se.Stage != arw2uhdr.StageRegister {
				t.Errorf("stage = %q, want %q", se.Stage, arw2uhdr.StageRegister)
			}
			if !errors.Is(err, tc.is) {
				t.Errorf("Convert() = %v, want it to wrap %v", err, tc.is)
			}
		})
	}
}

// TestNoRegistrarReportsTheIdentityNotZero is the other half of the switch. A nil stage has to
// leave Result describing "nothing was done", and the numbers matter: a zero Sx/Sy reads as
// "the raw was collapsed to a point", which is why identityRegistration exists rather than the
// zero value being left to speak for itself.
func TestNoRegistrarReportsTheIdentityNotZero(t *testing.T) {
	res, rend, err := runWithRegistrar(t, nil)
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if res.Registered {
		t.Error("Result.Registered is true with no Registrar installed")
	}
	if res.RegistrationSx != 1 || res.RegistrationSy != 1 {
		t.Errorf("Result.RegistrationSx/Sy = %v/%v with no Registrar, want the identity's 1/1: "+
			"a scale of 0 reads as a collapsed image rather than as an untouched one",
			res.RegistrationSx, res.RegistrationSy)
	}
	if res.RegistrationOxFrac != 0 || res.RegistrationOyFrac != 0 {
		t.Errorf("Result.RegistrationOxFrac/OyFrac = %v/%v with no Registrar, want 0/0",
			res.RegistrationOxFrac, res.RegistrationOyFrac)
	}
	// And the raw reaches the renderer as the decoder produced it, which is what makes the
	// marker assertion in the test above a statement about the stage rather than about the
	// pipeline's plumbing in general.
	if rend.gotRaw == nil || rend.gotRaw.Pix[0] != 0.6 {
		t.Errorf("the renderer got %v with no Registrar, want fakeDecoder's own 0.6", rend.gotRaw)
	}
}
