// Package specmeasure holds the real-data measurements behind the Ultra HDR
// spec-conformance fixes in internal/gainmap and internal/ultrahdr.
//
// Synthetic fixtures can show that a mechanism works; they cannot show that it mattered
// on the images this tool actually converts. Every finding these fixes address was
// measured on the seven Sony ARW + camera-JPEG pairs that live beside the module root, so
// the verification lives here, runs the real pipeline end to end, and prints the numbers.
//
// The tests skip when the samples are absent (and under `go test -short`, since decoding
// seven 20 MP raws is a minutes-long job, not a unit test). They are measurements kept
// executable, not gates on a build.
package specmeasure

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	arw2uhdr "github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/opts"
	"github.com/invis/arw2uhdr/internal/register"
	"github.com/invis/arw2uhdr/internal/xmath"
)

// sceneNames are the seven capture pairs the fixes were measured against.
var sceneNames = []string{
	"DSC00468", "DSC01062", "DSC01063", "DSC01220", "DSC01617", "DSC01885", "DSC02028",
}

// samplePaths resolves one scene's ARW and JPEG. `samples` and `jpegs` are siblings of
// the module root, and this package sits at <module>/internal/specmeasure, so three ".."
// reach them. TestSamplePathDepth pins that count so a wrong one fails loudly instead of
// skipping every measurement in silence.
func samplePaths(name string) (arw, jpg string) {
	return filepath.Join("..", "..", "..", "samples", name+".ARW"),
		filepath.Join("..", "..", "..", "jpegs", name+".JPG")
}

// scene is one capture decoded, lens-corrected and registered onto the JPEG grid — every
// pipeline stage before the HDR rendition, which is the part that does not depend on
// --strength and therefore only has to run once per scene.
type scene struct {
	Name       string
	BaseJPEG   []byte              // the camera JPEG bytes, i.e. the SDR base as shipped
	SDRLinear  *imaging.Image      // the JPEG linearised out of sRGB
	RawAligned *imaging.Image      // the decoded raw, lens-corrected and registered to the JPEG
	Meta       *arw2uhdr.RawMeta   // what LibRaw reported about the frame
	Space      arw2uhdr.ColorSpace // the base JPEG's colour space, as the pipeline resolves it
}

// render runs the shipped HDR renderer over this scene the way Converter.Convert does —
// including the per-frame specialisation, which is not optional: the renderer reads
// RawMeta.LinearLimit from the scene (it ranges 0.43024-0.48855 across these seven
// captures, so no constant is right) and a measurement that skipped ForScene would be
// measuring a rendition the product does not ship.
func (sc *scene) render(ctx context.Context, o arw2uhdr.Options) (*imaging.Image, error) {
	r := arw2uhdr.New(o).Renderer
	if sr, ok := r.(arw2uhdr.SceneRenderer); ok {
		r = sr.ForScene(arw2uhdr.Scene{
			Raw:        sc.Meta,
			BaseSpace:  sc.Space,
			BaseWidth:  sc.SDRLinear.W,
			BaseHeight: sc.SDRLinear.H,
		})
	}
	hdr, err := r.Render(ctx, (*arw2uhdr.Image)(sc.SDRLinear), (*arw2uhdr.Image)(sc.RawAligned))
	if err != nil {
		return nil, err
	}
	return (*imaging.Image)(hdr), nil
}

// loadScene runs decode -> lens correction -> registration for one capture, using the
// shipped pipeline stages so the measurement sees exactly what a real conversion sees.
// The steps between the stages mirror Converter.Convert, whose equivalents are unexported.
func loadScene(ctx context.Context, name string, o arw2uhdr.Options) (*scene, error) {
	arwPath, jpgPath := samplePaths(name)
	c := arw2uhdr.New(o)

	img, meta, err := c.Decoder.Decode(ctx, arwPath)
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", arwPath, err)
	}
	if img, err = c.Corrector.Correct(ctx, img, arwPath); err != nil {
		return nil, fmt.Errorf("lens-correct %s: %w", arwPath, err)
	}
	jpg, err := imaging.LoadImage(jpgPath)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", jpgPath, err)
	}
	base, err := os.ReadFile(jpgPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", jpgPath, err)
	}

	sdrLin := imaging.New(jpg.W, jpg.H)
	imaging.ParallelRows(jpg.H, func(y0, y1 int) {
		for i := y0 * jpg.W * 3; i < y1*jpg.W*3; i++ {
			sdrLin.Pix[i] = color.SRGBDecode(jpg.Pix[i])
		}
	})

	// arw2uhdr.Image and imaging.Image are the same struct — the public one is a defined
	// type rather than an alias so that `go doc` shows its fields and its len(Pix)==W*H*3
	// invariant (review finding A6). The pointer conversion is exact and free.
	rawAligned := (*imaging.Image)(img)
	// Resize only when the grids actually differ. On all seven samples the lens-corrected
	// raw already arrives at the JPEG's 5472x3648 (the vendor inset crop does it), and the
	// resize changes 0 of 59885568 samples, so this is bit-exact and skips a 228 MiB
	// allocation. Converter.Convert makes the same test for the same reason.
	if rawAligned.W != jpg.W || rawAligned.H != jpg.H {
		rawAligned = rawAligned.Resize(jpg.W, jpg.H)
	}
	if o.Register {
		aff := register.Estimate(jpg, rawAligned, opts.Register(o))
		rawAligned = aff.Apply(rawAligned, jpg.W, jpg.H)
	}
	// Every sample here is a Sony camera JPEG: no ICC profile, EXIF ColorSpace=1 and
	// InteropIndex "R98", which is sRGB. Naming it rather than leaving the zero value
	// means the renderer gets the same Space the pipeline resolves for these files.
	return &scene{
		Name: name, BaseJPEG: base, SDRLinear: sdrLin, RawAligned: rawAligned,
		Meta: meta, Space: arw2uhdr.SpaceSRGB,
	}, nil
}

// gainmapOptionsFor resolves the shipped gain-map settings for o, so a measurement
// encodes what the CLI encodes rather than bare defaults.
//
// It used to be a third hand-written copy of arw2uhdr.Options.gainmapOptions, alongside
// internal/opts's; it now delegates, so there is one mirror of the library's resolver and
// equiv_test.go checks that one by execution. Callers that sweep AppliedStrength still
// overwrite it after the call — the point of those sweeps is the field itself.
func gainmapOptionsFor(o arw2uhdr.Options) gainmap.Options { return opts.GainMap(o) }

// renderWeight is the weight a conforming Ultra HDR renderer applies to a gain map on a
// display with headroomStops = log2(maxDisplayBoost) of headroom.
func renderWeight(m gainmap.Metadata, headroomStops float64) float64 {
	if m.CapacityMax <= m.CapacityMin {
		return 1
	}
	return xmath.Clamp01((headroomStops - m.CapacityMin) / (m.CapacityMax - m.CapacityMin))
}

// peakRenderedStops is the boost, in stops, that a display with the given headroom
// actually delivers at the map's brightest sample. That sample encodes to 255, so its
// log recovery is 1 and its stored boost is exactly MaxLog2; every dimmer sample scales
// by the same weight, so this one number characterises the whole map.
func peakRenderedStops(m gainmap.Metadata, headroomStops float64) float64 {
	return renderWeight(m, headroomStops) * max(m.MaxLog2[0], m.MaxLog2[1], m.MaxLog2[2])
}
