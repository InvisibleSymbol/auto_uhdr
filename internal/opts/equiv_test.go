package opts

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/hdrbuild"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/raw"
	"github.com/invis/arw2uhdr/internal/sonylens"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// The resolvers in stages.go are a mirror of unexported methods, and a mirror checked by
// reading is a mirror that drifts — that is how four tools ended up rendering a mode the
// product had stopped shipping. The tests here check it by execution instead: each one
// runs the library's own stage (the exported constructor in stages.go, which calls the
// unexported resolver) beside the same stage configured from this package, on the same
// input, and compares the output. Nothing about the mapping is restated; if the library
// changes how it configures a stage, the two outputs stop matching.
//
// The configurations below are deliberately non-default in every field the mapping
// touches, because a mirror that has dropped an assignment still agrees on the defaults.

func equivOptions() []struct {
	name string
	o    arw2uhdr.Options
} {
	shipped := arw2uhdr.DefaultOptions()

	pushed := arw2uhdr.DefaultOptions()
	pushed.Mode = arw2uhdr.HDRDevelop
	pushed.Strength, pushed.Threshold, pushed.RampWidth, pushed.MaxBoost = 1.7, 0.35, 0.2, 2.5
	pushed.Chroma, pushed.ChromaTrack, pushed.BoostCurve, pushed.RawLift = 0.8, true, 0.7, 0.4
	pushed.GainMap = arw2uhdr.GainMapLuminance
	pushed.GainMapScale, pushed.GainMapQuality = 2, 55
	pushed.NoNeutralize = false
	pushed.Demosaic = arw2uhdr.DemosaicDHT
	pushed.Lens, pushed.Vignetting = arw2uhdr.LensDistortion, true

	highlight := arw2uhdr.DefaultOptions()
	highlight.Mode = arw2uhdr.HDRHighlight
	highlight.Strength, highlight.MaxBoost = 0.6, 4.0

	return []struct {
		name string
		o    arw2uhdr.Options
	}{
		{"shipped", shipped},
		{"pushed", pushed},
		{"highlight", highlight},
	}
}

// pub and inner move an image across the root package's type boundary. [arw2uhdr.Image]
// and [imaging.Image] are the same struct — the public one became a defined type rather
// than an alias so `go doc` shows its fields and its len(Pix) == W*H*3 invariant (review
// finding A6) — so the pointer conversion is exact, allocation-free, and checked by the
// compiler: it stops compiling the moment the two structs stop matching.
func pub(im *imaging.Image) *arw2uhdr.Image   { return (*arw2uhdr.Image)(im) }
func inner(im *arw2uhdr.Image) *imaging.Image { return (*imaging.Image)(im) }

// testPair returns an SDR-linear base and a RAW-linear frame of the same size, with
// blown highlights in the raw that the SDR has clipped — the situation every mode is
// meant to act on, so a mode difference actually shows up in the pixels.
func testPair(w, h int) (sdr, rawLin *imaging.Image) {
	sdr, rawLin = imaging.New(w, h), imaging.New(w, h)
	rng := rand.New(rand.NewSource(1))
	for y := range h {
		for x := range w {
			i := (y*w + x) * 3
			base := float32(x) / float32(w-1)              // left-to-right ramp
			hot := float32(math.Max(0, float64(base)*4-2)) // upper half runs into clipping
			for c := range 3 {
				tint := 1 + 0.15*float32(c)
				sdr.Pix[i+c] = min(base*tint+0.02*rng.Float32(), 1)
				rawLin.Pix[i+c] = base*tint + hot + 0.02*rng.Float32()
			}
		}
	}
	return sdr, rawLin
}

func TestHDRBuildMatchesTheLibraryRenderer(t *testing.T) {
	ctx := context.Background()
	sdr, rawLin := testPair(64, 48)
	for _, c := range equivOptions() {
		t.Run(c.name, func(t *testing.T) {
			want, err := arw2uhdr.NewRawBoostRenderer(c.o).Render(ctx, pub(sdr), pub(rawLin))
			if err != nil {
				t.Fatalf("library renderer: %v", err)
			}
			got, _, err := hdrbuild.Compute(sdr, rawLin, HDRBuild(c.o))
			if err != nil {
				t.Fatalf("hdrbuild.Compute with opts.HDRBuild: %v", err)
			}
			if got.W != want.W || got.H != want.H {
				t.Fatalf("size %dx%d, want %dx%d", got.W, got.H, want.W, want.H)
			}
			for i := range want.Pix {
				if got.Pix[i] != want.Pix[i] {
					t.Fatalf("sample %d = %v, want %v: opts.HDRBuild no longer configures "+
						"hdrbuild the way arw2uhdr.Options.hdrOptions does",
						i, got.Pix[i], want.Pix[i])
				}
			}
		})
	}
}

// baseJPEG is a real JPEG for the encoder to wrap; its content does not matter to the
// mapping, only that both sides get the identical bytes.
func baseJPEG(t *testing.T, im *imaging.Image) []byte {
	t.Helper()
	rgba := image.NewRGBA(image.Rect(0, 0, im.W, im.H))
	for y := range im.H {
		for x := range im.W {
			i := (y*im.W + x) * 3
			to8 := func(v float32) uint8 { return uint8(min(max(v, 0), 1)*254 + 0.5) }
			rgba.SetRGBA(x, y, color.RGBA{to8(im.Pix[i]), to8(im.Pix[i+1]), to8(im.Pix[i+2]), 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, rgba, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatalf("encoding the test base JPEG: %v", err)
	}
	return buf.Bytes()
}

func TestGainMapAndEncodeMatchTheLibraryEncoder(t *testing.T) {
	ctx := context.Background()
	sdr, rawLin := testPair(48, 32)
	base := baseJPEG(t, sdr)

	for _, c := range equivOptions() {
		t.Run(c.name, func(t *testing.T) {
			hdr, err := arw2uhdr.NewRawBoostRenderer(c.o).Render(ctx, pub(sdr), pub(rawLin))
			if err != nil {
				t.Fatalf("renderer: %v", err)
			}
			want, err := arw2uhdr.NewGoEncoder(c.o).Encode(ctx, base, pub(sdr), hdr)
			if err != nil {
				t.Fatalf("library encoder: %v", err)
			}

			gm, meta, err := gainmap.Compute(sdr, inner(hdr), GainMap(c.o))
			if err != nil {
				t.Fatalf("gainmap.Compute with opts.GainMap: %v", err)
			}
			got, err := ultrahdr.Encode(base, gm, meta, Encode(c.o))
			if err != nil {
				t.Fatalf("ultrahdr.Encode with opts.Encode: %v", err)
			}

			if gm.Channels != want.GainMapChannels {
				t.Errorf("gain map has %d channels, library produced %d: opts.GainMap "+
					"disagrees with gainmapOptions about --gainmap", gm.Channels, want.GainMapChannels)
			}
			if !bytes.Equal(got, want.Data) {
				// Length first: a quality difference moves it, a metadata difference
				// usually does not, and knowing which narrows the mapping field.
				t.Fatalf("encoded file differs (%d bytes vs the library's %d): opts.GainMap "+
					"/ opts.Encode no longer configure the encoder the way "+
					"arw2uhdr.Options.gainmapOptions / encodeOptions do", len(got), len(want.Data))
			}
		})
	}
}

// samplePath resolves a sample ARW relative to the repo; sample-driven tests skip if it
// is unavailable. The package lives at <module>/internal/opts and `samples` is a sibling
// of the module root, so exactly three ".." are needed.
func samplePath(name string) string {
	return filepath.Join("..", "..", "..", "samples", name)
}

// TestSamplePathIsRepoSibling pins samplePath's depth, so an off-by-one in the ".." count
// makes the sample-driven tests fail rather than skip silently forever.
func TestSamplePathIsRepoSibling(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	modRoot := wd
	for {
		if _, err := os.Stat(filepath.Join(modRoot, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(modRoot)
		if parent == modRoot {
			t.Fatalf("no go.mod found above %s", wd)
		}
		modRoot = parent
	}
	got, err := filepath.Abs(samplePath("DSC01617.ARW"))
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	if want := filepath.Join(filepath.Dir(modRoot), "samples", "DSC01617.ARW"); got != want {
		t.Fatalf("samplePath resolves to %s, want %s", got, want)
	}
}

func requireSample(t *testing.T, name string) string {
	t.Helper()
	p := samplePath(name)
	if _, err := os.Stat(p); err != nil {
		t.Skipf("sample %s not present", p)
	}
	return p
}

// Warp's mapping is checked against the library's corrector on real lens parameters:
// ReadARW is cheap (it reads metadata, not pixels), so the image warped through it can be
// a synthetic one and the test still exercises the configuration that matters.
func TestWarpMatchesTheLibraryCorrector(t *testing.T) {
	p := requireSample(t, "DSC01617.ARW")
	cp, err := sonylens.ReadARW(p)
	if err != nil {
		t.Fatalf("ReadARW: %v", err)
	}
	if !cp.HasDistortion {
		t.Skipf("%s carries no distortion profile", p)
	}
	src, _ := testPair(96, 64)
	ctx := context.Background()

	for _, c := range equivOptions() {
		t.Run(c.name, func(t *testing.T) {
			if c.o.Lens == arw2uhdr.LensOff {
				t.Skip("the corrector is disabled, so there is no warp config to compare")
			}
			want, err := arw2uhdr.NewEmbeddedLensCorrector(c.o).Correct(ctx, pub(src.Clone()), p)
			if err != nil {
				t.Fatalf("library corrector: %v", err)
			}
			got := sonylens.Warp(src.Clone(), cp, Warp(c.o))
			if got.W != want.W || got.H != want.H {
				t.Fatalf("size %dx%d, want %dx%d", got.W, got.H, want.W, want.H)
			}
			for i := range want.Pix {
				if got.Pix[i] != want.Pix[i] {
					t.Fatalf("sample %d = %v, want %v: opts.Warp no longer configures "+
						"sonylens the way arw2uhdr.Options.warpConfig does",
						i, got.Pix[i], want.Pix[i])
				}
			}
		})
	}
}

// This is the one comparison in the file that tolerates a difference, and only because
// LibRaw's DHT interpolator is not bit-reproducible: it is OpenMP-parallelised, and a few
// samples come out depending on how the threads were scheduled. Measured here on
// DSC01617.ARW — six decodes down one code path with identical options — two of the five
// repeats disagreed with the first on 53 of 59,885,568 samples (8.9e-7 of them) by at most
// 1.05e-3, and the other three were bit-identical; under OMP_NUM_THREADS=1 all six agreed
// exactly. AHD is reproducible either way, so only the pushed configuration is affected.
//
// The tolerance is far too narrow to hide the drift this test exists to catch — swapping
// only the demosaic moves 96.6% of the samples by up to 0.377 — and the cross-check at the
// end measures that gap on the run's own decodes rather than asking anyone to trust it.
const (
	decodeNoiseFrac = 1e-4 // 113x the measured noise, ~4 orders of magnitude under a drift
	decodeNoiseMax  = 1e-2 // 10x the measured noise, 38x under a drift
)

// The decode is the slow one — two full LibRaw develops of a 20 MB file per configuration —
// so it runs only outside -short, and only once per distinct decode setup: Raw() reads
// nothing from the options but Demosaic, so configurations that resolve to the same
// raw.Opts would re-prove the same thing.
func TestRawMatchesTheLibraryDecoder(t *testing.T) {
	if testing.Short() {
		t.Skip("full raw decode")
	}
	p := requireSample(t, "DSC01617.ARW")
	ctx := context.Background()

	// One decimated decode per distinct configuration, kept for the cross-check below.
	// Subtests run sequentially, so appending from inside one needs no synchronisation.
	var thumbs []struct {
		name string
		pix  []float32
	}
	seen := map[raw.Opts]bool{}
	for _, c := range equivOptions() {
		if seen[Raw(c.o)] {
			continue
		}
		seen[Raw(c.o)] = true
		t.Run(c.name, func(t *testing.T) {
			want, wmeta, err := arw2uhdr.NewLibRawDecoder(c.o).Decode(ctx, p)
			got, gmeta, rerr := raw.Decode(p, Raw(c.o))
			// Both sides call the same LibRaw. When neither can decode, there is no
			// decoder to mirror and nothing this test can assert — that is the case in a
			// build without cgo, where raw.Decode is a stub. Skipping only when BOTH fail
			// keeps the drift check alive: a failure on one side alone is a disagreement,
			// which is exactly what this test is for.
			if err != nil && rerr != nil {
				t.Skipf("no LibRaw decoder available (library: %v; raw.Decode: %v)", err, rerr)
			}
			if err != nil {
				t.Fatalf("library decoder: %v (raw.Decode with opts.Raw succeeded)", err)
			}
			if rerr != nil {
				t.Fatalf("raw.Decode with opts.Raw: %v (the library decoder succeeded)", rerr)
			}
			// gmeta is raw.Meta and wmeta is arw2uhdr.RawMeta: the same fields in the same
			// order, but distinct types since the public one stopped being an alias, so
			// they cannot be compared with ==. %+v prints field names, so equal strings
			// mean equal fields AND the same set of them — a field added on one side only
			// fails here, which a hand-written field-by-field comparison would not catch.
			if g, w := fmt.Sprintf("%+v", *gmeta), fmt.Sprintf("%+v", *wmeta); g != w {
				t.Fatalf("metadata %s, want %s", g, w)
			}
			if got.W != want.W || got.H != want.H {
				t.Fatalf("size %dx%d, want %dx%d", got.W, got.H, want.W, want.H)
			}
			frac, maxAbs := pixDiff(got.Pix, want.Pix)
			if frac > decodeNoiseFrac || maxAbs > decodeNoiseMax {
				t.Fatalf("decoded pixels differ on %.3e of samples by up to %.3e (tolerating "+
					"%.0e and %.0e): opts.Raw no longer configures LibRaw the way "+
					"arw2uhdr.Options.rawOpts does (demosaic %d vs the library's)",
					frac, maxAbs, decodeNoiseFrac, decodeNoiseMax, Raw(c.o).Demosaic)
			}
			thumbs = append(thumbs, struct {
				name string
				pix  []float32
			}{c.name, decimate(want.Pix)})
		})
	}

	// Every pair above resolved to a different raw.Opts, so their decodes have to disagree
	// by much more than the tolerance -- otherwise the tolerance is wide enough to swallow a
	// real drift and the checks in the loop prove nothing.
	for i, a := range thumbs {
		for _, b := range thumbs[i+1:] {
			frac, maxAbs := pixDiff(a.pix, b.pix)
			t.Logf("%s vs %s decode: %.3e of samples differ, max |delta| %.3e",
				a.name, b.name, frac, maxAbs)
			if frac < 1000*decodeNoiseFrac {
				t.Errorf("%s and %s decode to within %.3e of samples (max |delta| %.3e), "+
					"but tolerate %.0e: the tolerance no longer discriminates between "+
					"LibRaw's own noise and a configuration difference",
					a.name, b.name, frac, maxAbs, decodeNoiseFrac)
			}
		}
	}
}

// pixDiff reports the fraction of samples on which two decodes disagree, and the largest
// absolute disagreement. NaN never appears in a LibRaw develop, so exact inequality is the
// right test for "differ" here and a stricter one than a threshold.
func pixDiff(a, b []float32) (frac, maxAbs float64) {
	if len(a) != len(b) || len(a) == 0 {
		return 1, math.Inf(1)
	}
	n := 0
	for i := range a {
		if a[i] == b[i] {
			continue
		}
		n++
		if d := math.Abs(float64(a[i]) - float64(b[i])); d > maxAbs {
			maxAbs = d
		}
	}
	return float64(n) / float64(len(a)), maxAbs
}

// decimate keeps every 997th sample: a prime stride, so the survivors are not all the same
// colour channel or the same column of every row, and 60,066 of them out of 59,885,568 cost
// a few hundred KB to hold where the whole decode costs 240 MB.
func decimate(p []float32) []float32 {
	out := make([]float32, 0, len(p)/997+1)
	for i := 0; i < len(p); i += 997 {
		out = append(out, p[i])
	}
	return out
}
