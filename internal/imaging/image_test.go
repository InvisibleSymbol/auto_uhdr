package imaging

import (
	"errors"
	"math"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSampleBilinearExactAndInterp(t *testing.T) {
	im := New(2, 1)
	im.Set(0, 0, 0, 0, 0)
	im.Set(1, 0, 1, 1, 1)
	if r, _, _ := im.SampleBilinear(0, 0); r != 0 {
		t.Errorf("left sample=%v want 0", r)
	}
	if r, _, _ := im.SampleBilinear(1, 0); r != 1 {
		t.Errorf("right sample=%v want 1", r)
	}
	if r, _, _ := im.SampleBilinear(0.5, 0); math.Abs(float64(r)-0.5) > 1e-6 {
		t.Errorf("mid sample=%v want 0.5", r)
	}
}

func TestSampleBilinearClampsBorder(t *testing.T) {
	im := New(4, 4)
	im.Set(0, 0, 0.7, 0.7, 0.7)
	if r, _, _ := im.SampleBilinear(-5, -5); r != 0.7 {
		t.Errorf("out-of-range clamp=%v want 0.7", r)
	}
}

func TestResizeIdentity(t *testing.T) {
	im := New(8, 6)
	for i := range im.Pix {
		im.Pix[i] = float32(i%7) / 7
	}
	out := im.Resize(8, 6)
	for i := range im.Pix {
		if math.Abs(float64(out.Pix[i]-im.Pix[i])) > 1e-6 {
			t.Fatalf("identity resize changed pixel %d: %v vs %v", i, out.Pix[i], im.Pix[i])
		}
	}
}

func TestClone(t *testing.T) {
	im := New(3, 3)
	im.Pix[4] = 0.5
	c := im.Clone()
	c.Pix[4] = 0.9
	if im.Pix[4] != 0.5 {
		t.Error("Clone did not deep-copy")
	}
}

func TestBoxBlurUniformIsInvariant(t *testing.T) {
	w, h := 20, 15
	src := make([]float64, w*h)
	for i := range src {
		src[i] = 0.42
	}
	out := BoxBlurF(src, w, h, 3, 2)
	for i, v := range out {
		if math.Abs(v-0.42) > 1e-9 {
			t.Fatalf("uniform blur drifted at %d: %v", i, v)
		}
	}
}

func TestBoxBlurConservesMeanAndSpreads(t *testing.T) {
	w, h := 21, 21
	src := make([]float64, w*h)
	src[10*w+10] = 1 // central impulse
	out := BoxBlurF(src, w, h, 2, 1)
	// center should have spread out (strictly less than 1)
	if out[10*w+10] >= 1 {
		t.Errorf("impulse did not spread: center=%v", out[10*w+10])
	}
	// a single separable box blur conserves total mass in the interior
	var sum float64
	for _, v := range out {
		sum += v
	}
	if math.Abs(sum-1) > 1e-6 {
		t.Errorf("blur did not conserve mass: sum=%v want 1", sum)
	}
}

func TestBoxBlurZeroRadiusCopies(t *testing.T) {
	src := []float64{1, 2, 3, 4}
	out := BoxBlurF(src, 2, 2, 0, 1)
	out[0] = 99
	if src[0] != 1 {
		t.Error("zero-radius blur must return an independent copy")
	}
}

// TestParallelBandsPanicReachesTheCaller pins the fix for an unrecoverable crash: a panic on a
// goroutine the caller did not start cannot be recovered by that caller, so any bug inside a
// ParallelBands worker used to take the whole process down — including a library host's. The
// panic must now surface on the caller's goroutine, wrapped in a WorkerPanic that keeps the
// original value. Without the fix this test does not fail, it kills the test binary.
func TestParallelBandsPanicReachesTheCaller(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(4)) // force real workers, restore after

	sentinel := errors.New("worker exploded")
	var got any
	func() {
		defer func() { got = recover() }()
		ParallelBands(1024, func(lo, _ int) {
			if lo > 0 { // panic in a band that is not the caller's inline work
				panic(sentinel)
			}
		})
	}()

	if got == nil {
		t.Fatal("ParallelBands swallowed a worker panic; it must re-panic on the caller's goroutine")
	}
	wp, ok := got.(WorkerPanic)
	if !ok {
		t.Fatalf("recovered %T (%v), want a WorkerPanic", got, got)
	}
	if wp.Value != any(sentinel) {
		t.Errorf("WorkerPanic.Value = %v, want the original panic value %v", wp.Value, sentinel)
	}
	if !errors.Is(wp, sentinel) {
		t.Error("errors.Is(WorkerPanic, original) = false; Unwrap must expose an error panic value")
	}
	if len(wp.Stack) == 0 || !strings.Contains(wp.Error(), "worker exploded") {
		t.Errorf("WorkerPanic lost the context: %q", wp.Error())
	}
}

// TestParallelBandsRunsEveryIndexExactlyOnce guards the band arithmetic the panic plumbing sits on.
func TestParallelBandsRunsEveryIndexExactlyOnce(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(4))
	const n = 1000
	seen := make([]int32, n)
	ParallelBands(n, func(lo, hi int) {
		for i := lo; i < hi; i++ {
			atomic.AddInt32(&seen[i], 1)
		}
	})
	for i, c := range seen {
		if c != 1 {
			t.Fatalf("index %d covered %d times, want exactly 1", i, c)
		}
	}
}

// TestSavePNG8RoundTripsAndReportsWriteFailures covers the file I/O pair, which had no test at
// all: SavePNG8 used to `defer f.Close()` and discard the result, so a flush failure at close
// time was reported to the caller as a successful save.
func TestSavePNG8RoundTripsAndReportsWriteFailures(t *testing.T) {
	path := t.TempDir() + "/out.png"
	im := New(3, 2)
	for y := range im.H {
		for x := range im.W {
			im.Set(x, y, float32(x)/2, float32(y), 0.5)
		}
	}
	if err := im.SavePNG8(path); err != nil {
		t.Fatalf("SavePNG8: %v", err)
	}
	back, err := LoadImage(path)
	if err != nil {
		t.Fatalf("LoadImage: %v", err)
	}
	if back.W != im.W || back.H != im.H {
		t.Fatalf("round trip changed dims: %dx%d, want %dx%d", back.W, back.H, im.W, im.H)
	}
	for i := range im.Pix {
		if math.Abs(float64(im.Pix[i]-back.Pix[i])) > 1.0/255 { // 8-bit quantisation
			t.Errorf("pixel %d: wrote %v, read back %v", i, im.Pix[i], back.Pix[i])
		}
	}
	// An unwritable destination must surface as an error, not a silent no-op.
	if err := im.SavePNG8(t.TempDir() + "/no/such/dir/out.png"); err == nil {
		t.Error("SavePNG8 to a nonexistent directory returned no error")
	}
	if _, err := LoadImage(t.TempDir() + "/missing.png"); err == nil {
		t.Error("LoadImage of a missing file returned no error")
	}
}

// BenchmarkParallelBandsTinyWork isolates the cost of the panic plumbing: the work per band is
// trivial, so what is being timed is almost entirely the dispatch — one extra deferred recover
// per band (NOT per pixel) plus one mutex-guarded check after the join. This is the worst case
// for that overhead; any real image loop does far more work per band.
func BenchmarkParallelBandsTinyWork(b *testing.B) {
	const n = 4096
	dst := make([]float64, n)
	b.ResetTimer()
	for range b.N {
		ParallelBands(n, func(lo, hi int) {
			for i := lo; i < hi; i++ {
				dst[i] = float64(i) * 0.5
			}
		})
	}
}

func BenchmarkBoxBlur(b *testing.B) {
	w, h := 512, 512
	src := make([]float64, w*h)
	for i := range src {
		src[i] = float64(i%255) / 255
	}
	b.ResetTimer()
	for range b.N {
		_ = BoxBlurF(src, w, h, 4, 3)
	}
}
