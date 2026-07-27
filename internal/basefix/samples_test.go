package basefix

import (
	"bytes"
	"fmt"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/icc"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/raw"
	"github.com/invis/arw2uhdr/internal/register"
	"github.com/invis/arw2uhdr/internal/sonylens"
)

// sampleNames are the project's seven RX100M7A pairs. DSC00468 is the control: the camera
// clipped none of it, so every "do no harm" claim has to survive it untouched.
var sampleNames = []string{
	"DSC00468", "DSC01062", "DSC01063", "DSC01220", "DSC01617", "DSC01885", "DSC02028",
}

// samplePath resolves a file in the samples/jpegs trees, which are siblings of the module
// root; this package sits at <module>/internal/basefix, so three ".." are needed.
// TestSamplePathIsRepoSibling pins the depth so a wrong one cannot turn every
// measurement below into a permanent silent skip.
func samplePath(dir, name string) string {
	return filepath.Join("..", "..", "..", dir, name)
}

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
	got, err := filepath.Abs(samplePath("samples", "DSC01617.ARW"))
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	if want := filepath.Join(filepath.Dir(modRoot), "samples", "DSC01617.ARW"); got != want {
		t.Fatalf("samplePath resolves to %s, want %s", got, want)
	}
}

// pair is one loaded sample, put through the same preparation the converter does: LibRaw
// with highlight blending, Sony's embedded lens profile, resize to the JPEG grid and
// residual registration. Measuring on anything less aligned would attribute registration
// error to the reconstruction.
type pair struct {
	name      string
	baseJPEG  []byte
	sdrLinear *imaging.Image
	rawLinear *imaging.Image
	linLimit  float64
	space     color.Space
}

func loadPair(t *testing.T, name string) pair {
	t.Helper()
	arwPath := samplePath("samples", name+".ARW")
	jpgPath := samplePath("jpegs", name+".JPG")
	for _, p := range []string{arwPath, jpgPath} {
		if _, err := os.Stat(p); err != nil {
			t.Skipf("sample %s not present (%v)", p, err)
		}
	}

	ro := raw.DefaultOpts()
	ro.Linear = true
	ro.Highlight = 2
	img, meta, err := raw.Decode(arwPath, ro)
	if err != nil {
		t.Skipf("raw.Decode(%s): %v", arwPath, err)
	}
	if cp, err := sonylens.ReadARW(arwPath); err == nil && cp.HasDistortion {
		img = sonylens.Warp(img, cp, sonylens.WarpConfig{CropScale: 1.0})
	}

	baseJPEG, err := os.ReadFile(jpgPath)
	if err != nil {
		t.Fatalf("reading %s: %v", jpgPath, err)
	}
	jpg, err := imaging.LoadImage(jpgPath)
	if err != nil {
		t.Fatalf("LoadImage(%s): %v", jpgPath, err)
	}
	space := icc.IdentifyJPEG(baseJPEG).Space
	if !space.Valid() {
		space = color.SRGB
	}
	sdrLin := imaging.New(jpg.W, jpg.H)
	if err := color.LinearizeRGB(sdrLin.Pix, jpg.Pix, space); err != nil {
		t.Fatalf("LinearizeRGB: %v", err)
	}

	rawAligned := img.Resize(jpg.W, jpg.H)
	aff := register.Estimate(jpg, rawAligned, register.Options{})
	rawAligned = aff.Apply(rawAligned, jpg.W, jpg.H)

	return pair{
		name: name, baseJPEG: baseJPEG, sdrLinear: sdrLin, rawLinear: rawAligned,
		linLimit: meta.LinearLimit, space: space,
	}
}

func (p pair) options() Options {
	o := DefaultOptions()
	o.Enabled = true
	o.Space = p.space
	o.RawLinearLimit = p.linLimit
	return o
}

// decodeCodes decodes a JPEG back to 8-bit RGB codes so two encodes can be compared in the
// only units that matter — what a viewer is handed.
func decodeCodes(t *testing.T, data []byte) (pix []uint8, w, h int) {
	t.Helper()
	im, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decoding produced JPEG: %v", err)
	}
	b := im.Bounds()
	w, h = b.Dx(), b.Dy()
	pix = make([]uint8, w*h*3)
	for y := range h {
		for x := range w {
			r, g, bl, _ := im.At(b.Min.X+x, b.Min.Y+y).RGBA()
			i := (y*w + x) * 3
			pix[i+0] = uint8(r >> 8)
			pix[i+1] = uint8(g >> 8)
			pix[i+2] = uint8(bl >> 8)
		}
	}
	return pix, w, h
}

// codeDiff summarises the per-channel code difference between two decoded frames.
type codeDiff struct {
	channels int
	moved    int
	sumAbs   float64
	maxAbs   int
	// maxLo and maxHi are the two codes that produced maxAbs. A code difference is not a
	// brightness difference — 42 codes apart means something very different at the bottom
	// of the range than at the top — so the worst case is also reported in stops.
	maxLo, maxHi uint8
	hist         [256]int64
}

func (d *codeDiff) add(a, b uint8) {
	d.channels++
	n := int(a) - int(b)
	if n < 0 {
		n = -n
	}
	if n > 0 {
		d.moved++
		d.sumAbs += float64(n)
		if n > d.maxAbs {
			d.maxAbs = n
			d.maxLo, d.maxHi = min(a, b), max(a, b)
		}
	}
	d.hist[n]++
}

// maxStops converts the worst per-channel difference into stops of linear luminance at the
// level where it occurred.
func (d *codeDiff) maxStops(s color.Space) float64 {
	lo := float64(s.Decode(float32(d.maxLo) / 255))
	hi := float64(s.Decode(float32(d.maxHi) / 255))
	if lo <= 0 || hi <= 0 {
		return math.Inf(1)
	}
	return math.Log2(hi / lo)
}

func (d *codeDiff) movedFrac() float64 {
	if d.channels == 0 {
		return 0
	}
	return float64(d.moved) / float64(d.channels)
}

func (d *codeDiff) meanAbs() float64 {
	if d.moved == 0 {
		return 0
	}
	return d.sumAbs / float64(d.moved)
}

func (d *codeDiff) rms() float64 {
	if d.channels == 0 {
		return 0
	}
	var s float64
	for v, n := range d.hist {
		s += float64(v) * float64(v) * float64(n)
	}
	return math.Sqrt(s / float64(d.channels))
}

// TestNoOpControlIsByteIdentical is the control the whole package has to pass: a frame the
// camera did not clip must come back as the caller's own bytes, by identity, with no
// re-encode at all.
func TestNoOpControlIsByteIdentical(t *testing.T) {
	p := loadPair(t, "DSC00468")
	res, err := Apply(p.baseJPEG, p.sdrLinear, p.rawLinear, p.options())
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if res.Changed {
		t.Errorf("Changed = true on an unclipped frame (%.4f%% clipped); "+
			"nothing above the clip point means nothing to repair",
			100*res.Stats.ClippedFrac)
	}
	if &res.JPEG[0] != &p.baseJPEG[0] || len(res.JPEG) != len(p.baseJPEG) {
		t.Errorf("base JPEG was re-encoded (%d -> %d bytes) on an unclipped frame; "+
			"the codec's losses must not be spent on an image that gains nothing",
			len(p.baseJPEG), len(res.JPEG))
	}
	if res.SDRLinear != p.sdrLinear {
		t.Error("SDRLinear is a new image on an unclipped frame; it must be the caller's own")
	}
	if res.Stats.ClippedFrac > 0.0005 {
		t.Errorf("DSC00468 measured %.4f%% clipped; it is the control because it is ~0",
			100*res.Stats.ClippedFrac)
	}
}

// TestDisabledIsPassthrough pins the opt-out: Enabled false costs nothing and changes
// nothing, so the call is safe to add to the pipeline unconditionally.
func TestDisabledIsPassthrough(t *testing.T) {
	p := loadPair(t, "DSC01617")
	o := p.options()
	o.Enabled = false
	res, err := Apply(p.baseJPEG, p.sdrLinear, p.rawLinear, o)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if res.Changed || &res.JPEG[0] != &p.baseJPEG[0] || res.SDRLinear != p.sdrLinear {
		t.Error("Enabled=false must return the caller's own base and image by identity")
	}
	if !DefaultOptions().Enabled {
		return
	}
	t.Error("DefaultOptions must be inert: turning this on changes the output image and " +
		"is a decision for the caller")
}

// TestMetadataSurvivesReencode checks the part of a re-encode that is silently lost by
// default. Go's image/jpeg writes no APPn at all, so without the splice every converted
// file would lose its EXIF.
func TestMetadataSurvivesReencode(t *testing.T) {
	p := loadPair(t, "DSC01617")
	res, err := ReencodeOnly(p.baseJPEG, p.sdrLinear, p.options())
	if err != nil {
		t.Fatalf("ReencodeOnly: %v", err)
	}
	srcEXIF, outEXIF := icc.ExtractEXIF(p.baseJPEG), icc.ExtractEXIF(res.JPEG)
	if len(srcEXIF) == 0 {
		t.Fatal("the sample has no EXIF; this test cannot show it is preserved")
	}
	if !bytes.Equal(srcEXIF, outEXIF) {
		t.Errorf("EXIF changed across re-encode: %d bytes in, %d bytes out",
			len(srcEXIF), len(outEXIF))
	}
	srcID, outID := icc.IdentifyJPEG(p.baseJPEG), icc.IdentifyJPEG(res.JPEG)
	if srcID.Space != outID.Space {
		t.Errorf("colour-space identification changed across re-encode: %v -> %v; "+
			"the downstream pipeline reads this back off the file", srcID.Space, outID.Space)
	}
	if len(res.DroppedSegments) > 0 {
		t.Logf("dropped segments: %v (expected, MPF indexes offsets into the old file)",
			res.DroppedSegments)
	}
	t.Logf("%s: %d -> %d bytes at q%d, %d bytes of carried metadata",
		p.name, len(p.baseJPEG), len(res.JPEG), p.options().Quality, res.Stats.MetadataBytes)
}

// TestReencodeCostIsSeparableFromReconstruction is the measurement that keeps the headline
// numbers honest. The codec moves pixels on its own; anything attributed to reconstruction
// has to be measured against a re-encode of untouched pixels, not against the camera file.
func TestReencodeCostIsSeparableFromReconstruction(t *testing.T) {
	if testing.Short() {
		t.Skip("full-size decode plus three JPEG encodes")
	}
	p := loadPair(t, "DSC01617")
	o := p.options()

	orig, w, h := decodeCodes(t, p.baseJPEG)
	plain, err := ReencodeOnly(p.baseJPEG, p.sdrLinear, o)
	if err != nil {
		t.Fatalf("ReencodeOnly: %v", err)
	}
	plainPix, pw, ph := decodeCodes(t, plain.JPEG)
	if pw != w || ph != h {
		t.Fatalf("re-encode changed dimensions: %dx%d -> %dx%d", w, h, pw, ph)
	}
	var codec codeDiff
	for i := range orig {
		codec.add(orig[i], plainPix[i])
	}
	t.Logf("codec alone (q%d, 4:2:0): %.2f%% of channels move, mean |Δ| %.2f, "+
		"RMS %.2f, max %d codes (%d->%d, %.3f stops), %d -> %d bytes",
		o.Quality, 100*codec.movedFrac(), codec.meanAbs(), codec.rms(), codec.maxAbs,
		codec.maxLo, codec.maxHi, codec.maxStops(o.Space),
		len(p.baseJPEG), len(plain.JPEG))

	res, err := Apply(p.baseJPEG, p.sdrLinear, p.rawLinear, o)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !res.Changed {
		t.Fatalf("%s reconstructed nothing (%.3f%% clipped)", p.name, 100*res.Stats.ClippedFrac)
	}
	fixPix, _, _ := decodeCodes(t, res.JPEG)
	var total, recon codeDiff
	for i := range orig {
		total.add(orig[i], fixPix[i])
		recon.add(plainPix[i], fixPix[i])
	}
	t.Logf("codec+reconstruction vs camera file: %.2f%% move, mean |Δ| %.2f, RMS %.2f, max %d",
		100*total.movedFrac(), total.meanAbs(), total.rms(), total.maxAbs)
	t.Logf("reconstruction alone (vs re-encoded control): %.2f%% move, mean |Δ| %.2f, "+
		"RMS %.2f, max %d codes (%d->%d, %.3f stops)",
		100*recon.movedFrac(), recon.meanAbs(), recon.rms(), recon.maxAbs,
		recon.maxLo, recon.maxHi, recon.maxStops(o.Space))

	if codec.rms() <= 0 {
		t.Error("the codec moved nothing at all, which cannot be true for 4:2:0 " +
			"re-encoding of a camera JPEG; the control is not measuring what it claims")
	}
	if recon.rms() >= total.rms() {
		t.Errorf("reconstruction-only RMS %.3f is not below the combined %.3f; the "+
			"subtraction is not isolating anything", recon.rms(), total.rms())
	}
}

// TestDoNoHarmOnUnclippedPixels is the priority-one measurement, taken before the codec so
// it describes the reconstruction's own behaviour: pixels the camera did not clip must
// come back with the same stored code.
func TestDoNoHarmOnUnclippedPixels(t *testing.T) {
	if testing.Short() {
		t.Skip("full-size decode")
	}
	for _, name := range sampleNames {
		t.Run(name, func(t *testing.T) {
			p := loadPair(t, name)
			res, err := Apply(p.baseJPEG, p.sdrLinear, p.rawLinear, p.options())
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			st := res.Stats
			t.Logf("clipped %.3f%% (fully %.3f%%), blended %.2f%%, changed %.2f%%",
				100*st.ClippedFrac, 100*st.FullyClippedFrac, 100*st.BlendedFrac,
				100*st.ChangedFrac)
			t.Logf("unclipped pixels changed: %.4f%%, mean |Δ| %.2f, p99.9 %d, max %d codes",
				100*st.UnclippedChangedFrac, st.UnclippedMeanAbs,
				st.UnclippedP999Abs, st.UnclippedMaxAbs)
			if st.UnclippedChangedFrac > 0.10 {
				t.Errorf("%.2f%% of never-clipped pixels moved; the repair is supposed to "+
					"be confined to the run-up to the highlights", 100*st.UnclippedChangedFrac)
			}
			// The bound is structural, not fitted. A never-clipped pixel is only ever
			// touched by the shoulder, which maps [Knee, top] onto [Knee, 1]; the largest
			// encoded move it can produce is therefore 1-Knee, and the +1 is the 8-bit
			// rounding either side. If this ever fails, something other than the shoulder
			// is writing to unclipped pixels, which is the failure mode this package was
			// restructured to make impossible.
			bound := int(math.Ceil((1-st.Knee)*255)) + 1
			if st.UnclippedMaxAbs > bound {
				t.Errorf("an unclipped pixel moved by %d code values, past the shoulder's "+
					"own bound of %d for knee %.2f: something outside the tone curve is "+
					"rewriting pixels the camera did not clip",
					st.UnclippedMaxAbs, bound, st.Knee)
			}
		})
	}
}

// TestMeasureSamples is the sweep the package's reported numbers come from. It asserts
// only the properties that must hold on every sample; the rest is logged, because the
// point of the exercise is to be able to read the trade off real images.
func TestMeasureSamples(t *testing.T) {
	if testing.Short() {
		t.Skip("seven full-size decodes")
	}
	var rows []string
	for _, name := range sampleNames {
		t.Run(name, func(t *testing.T) {
			p := loadPair(t, name)
			res, err := Apply(p.baseJPEG, p.sdrLinear, p.rawLinear, p.options())
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			st := res.Stats
			rows = append(rows, fmt.Sprintf(
				"%s clip=%.3f%% (part %.3f%%/full %.3f%%) repaired=%.3f%% "+
					"range %.0f->%.0f sd %.2f->%.2f reclip=%.1f%% "+
					"avail %.2f/%.2f stops "+
					"unclipped %.4f%%/mean %.2f/p99.9 %d/max %d "+
					"extraGain %.2f/%.2f stops maxLevel %.3f (%.2f stops) "+
					"aboveLinLimit %.1f%% bytes %d->%d",
				name, 100*st.ClippedFrac, 100*st.PartlyClippedFrac, 100*st.FullyClippedFrac,
				100*st.RepairedFrac,
				st.RepairedCodeRangeBefore, st.RepairedCodeRange,
				st.RepairedStdDevBefore, st.RepairedStdDev, 100*st.ReclippedFrac,
				st.AvailableStopsSpread, st.AvailableStopsP999,
				100*st.UnclippedChangedFrac, st.UnclippedMeanAbs, st.UnclippedP999Abs,
				st.UnclippedMaxAbs,
				st.ExtraGainStopsMean, st.ExtraGainStopsMax,
				st.MaxLevel, st.ShoulderStops,
				100*st.AboveRawLinearLimitFrac, st.BytesBefore, st.BytesAfter))

			// A frame whose RAW is clipped in the same place as its JPEG has nothing to
			// recover, and demanding recovery there would be demanding an invention. The
			// assertion is therefore conditioned on the RAW actually holding a spread.
			if st.FullyClippedFrac > 0.001 && st.AvailableStopsSpread > 0.1 {
				if st.RepairedCodeRange <= st.RepairedCodeRangeBefore {
					t.Errorf("RAW holds %.2f stops of spread in the blown regions but the "+
						"output is still flat: code spread went %.0f -> %.0f",
						st.AvailableStopsSpread, st.RepairedCodeRangeBefore, st.RepairedCodeRange)
				}
				if st.ExtraGainStopsMax <= 0 {
					t.Error("the base did not get darker anywhere, so the gain map has " +
						"nothing to absorb — that cannot happen alongside a real repair")
				}
			}
		})
	}
	for _, r := range rows {
		t.Log(r)
	}
	if len(rows) > 0 {
		t.Log(strings.Repeat("-", 20) + " end of sweep")
	}
}

// TestKneeTradeoff prices the one setting that has no defensible default a priori. The
// knee is where the highlight roll-off starts, and it buys recovered structure inside the
// blown regions with contrast taken off the run-up to them. Both sides are real, both are
// measured here, and the default is chosen from this table rather than from taste.
//
// It runs on two samples with large blown regions, because a knee that is wrong is only
// visible where there is enough clipping for either side of the trade to show.
func TestKneeTradeoff(t *testing.T) {
	if testing.Short() {
		t.Skip("loads and reconstructs two 20MP frames per knee")
	}
	knees := []float64{0.60, 0.70, 0.78, 0.85, 0.92}
	var rows []string
	for _, name := range []string{"DSC01617", "DSC01062"} {
		p := loadPair(t, name)
		for _, k := range knees {
			o := p.options()
			o.Knee = k
			res, err := Apply(p.baseJPEG, p.sdrLinear, p.rawLinear, o)
			if err != nil {
				t.Fatalf("Apply(knee=%.2f): %v", k, err)
			}
			st := res.Stats
			rows = append(rows, fmt.Sprintf(
				"%s knee=%.2f (code %3.0f)  gained: range %2.0f sd %.2f reclip %5.1f%%  "+
					"cost: unclipped %6.3f%% mean %5.2f p99.9 %2d max %2d  "+
					"extraGain %.2f/%.2f stops",
				name, k, k*255,
				st.RepairedCodeRange, st.RepairedStdDev, 100*st.ReclippedFrac,
				100*st.UnclippedChangedFrac, st.UnclippedMeanAbs,
				st.UnclippedP999Abs, st.UnclippedMaxAbs,
				st.ExtraGainStopsMean, st.ExtraGainStopsMax))
		}
	}
	for _, r := range rows {
		t.Log(r)
	}
}
