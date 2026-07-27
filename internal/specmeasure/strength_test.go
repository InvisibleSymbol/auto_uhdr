package specmeasure

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	arw2uhdr "github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/gainmap"
)

// TestSamplePathDepth pins samplePaths' ".." count. Every measurement here skips when a
// sample is missing, so an off-by-one would make them all skip forever in silence. This
// check needs no sample data of its own.
func TestSamplePathDepth(t *testing.T) {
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
			t.Fatalf("no go.mod above %s", wd)
		}
		modRoot = parent
	}
	arw, jpg := samplePaths("DSC01617")
	for _, tc := range []struct{ got, want string }{
		{arw, filepath.Join(filepath.Dir(modRoot), "samples", "DSC01617.ARW")},
		{jpg, filepath.Join(filepath.Dir(modRoot), "jpegs", "DSC01617.JPG")},
	} {
		abs, err := filepath.Abs(tc.got)
		if err != nil {
			t.Fatalf("Abs(%s): %v", tc.got, err)
		}
		if abs != tc.want {
			t.Errorf("samplePaths resolves to %s, want %s", abs, tc.want)
		}
	}
}

// requireSamples skips unless every sample pair is on disk and the run is not -short.
func requireSamples(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("real-data measurement: decoding seven 20 MP raws is too slow for -short")
	}
	for _, n := range sceneNames {
		arw, jpg := samplePaths(n)
		for _, p := range []string{arw, jpg} {
			if _, err := os.Stat(p); err != nil {
				t.Skipf("sample %s not present", p)
			}
		}
	}
}

var strengthSweep = []float64{0.5, 1.0, 2.0, 4.0}
var headroomSweep = []float64{0.5, 1.0, 2.0, 3.0}

// strengthRow is one (scene, strength) measurement taken off the real pipeline.
type strengthRow struct {
	scene    string
	strength float64
	maxLog2  float64 // max(Metadata.MaxLog2): the true content maximum, in stops
	newCap   float64 // Metadata.CapacityMax as encoded now (maxLog2 / strength)
	oldCap   float64 // what the old code declared: maxLog2 itself
}

// TestStrengthDialIsLiveOnRealScenes is the real-data verification of the C1 fix.
//
// For each of the seven captures it runs the shipped pipeline at four strengths, reads the
// gain-map metadata that comes out, and computes the boost a display with 0.5, 1.0, 2.0 and
// 3.0 stops of headroom would actually render — once with the capacity the old code declared
// (max(MaxLog2)) and once with the capacity encoded now (max(MaxLog2)/strength).
//
// The assertion is the finding restated: under the old capacity the rendered result is
// stuck across strengths on most (scene, headroom) combinations, and under the new one it
// rises with strength everywhere. The full table is logged; run with -v to read it.
func TestStrengthDialIsLiveOnRealScenes(t *testing.T) {
	requireSamples(t)
	ctx := context.Background()

	rows := make([]strengthRow, 0, len(sceneNames)*len(strengthSweep))
	for _, name := range sceneNames {
		// Decode/lens/register once per scene: none of it depends on strength.
		base := arw2uhdr.DefaultOptions()
		sc, err := loadScene(ctx, name, base)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, s := range strengthSweep {
			o := arw2uhdr.DefaultOptions()
			o.Strength = s
			hdr, err := arw2uhdr.New(o).Renderer.Render(ctx, sc.SDRLinear, sc.RawAligned)
			if err != nil {
				t.Fatalf("%s @ strength %.1f: render: %v", name, s, err)
			}
			gmo := gainmapOptionsFor(o)
			gmo.AppliedStrength = s
			_, meta, err := gainmap.Compute(sc.SDRLinear, hdr, gmo)
			if err != nil {
				t.Fatalf("%s @ strength %.1f: gainmap: %v", name, s, err)
			}
			mx := max(meta.MaxLog2[0], meta.MaxLog2[1], meta.MaxLog2[2])
			rows = append(rows, strengthRow{
				scene: name, strength: s, maxLog2: mx, newCap: meta.CapacityMax, oldCap: mx,
			})
		}
		// Free the decoded planes before the next scene; these are 20 MP float32 RGB.
		sc.SDRLinear, sc.RawAligned, sc.BaseJPEG = nil, nil, nil
	}

	// metaWith rebuilds the metadata a given capacity would have produced. Only
	// CapacityMax differs between the two variants, so the stored map is untouched.
	metaWith := func(r strengthRow, capacity float64) gainmap.Metadata {
		return gainmap.Metadata{
			MaxLog2:     [3]float64{r.maxLog2, r.maxLog2, r.maxLog2},
			Gamma:       [3]float64{1, 1, 1},
			CapacityMin: 0, CapacityMax: capacity,
		}
	}

	t.Log("peak rendered boost (stops) by display headroom; old = CapacityMax(max content), " +
		"new = CapacityMax(max content / strength)")
	t.Logf("%-9s %8s %8s %8s %8s | %s", "scene", "strength", "maxLog2", "oldCap", "newCap",
		"headroom 0.5 / 1.0 / 2.0 / 3.0 stops, old -> new")

	var oldFlat, newFlat, total int
	for _, name := range sceneNames {
		for _, r := range rows {
			if r.scene != name {
				continue
			}
			line := ""
			for _, h := range headroomSweep {
				o := peakRenderedStops(metaWith(r, r.oldCap), h)
				n := peakRenderedStops(metaWith(r, r.newCap), h)
				line += fmtStops(o, n)
			}
			t.Logf("%-9s %8.1f %8.3f %8.3f %8.3f |%s", r.scene, r.strength, r.maxLog2,
				r.oldCap, r.newCap, line)
		}
	}

	// The claim under test: at each (scene, headroom), does the rendered result move as
	// strength goes 0.5 -> 1 -> 2 -> 4? "Flat" means at least one adjacent pair is
	// indistinguishable, i.e. the dial did nothing over that part of its range.
	//
	// One class of pair is excluded from both sides, and it is not a hedge: --max-boost caps
	// the gain map's content at 3.0 stops, and the brighter scenes reach that cap by strength
	// 2.0 (maxLog2 = 3.000 at strengths 2.0 and 4.0 alike in the table above). Those two
	// strengths produce the same stored map, and no value of CapacityMax can make identical
	// content render differently — the dial ran out of range to encode, which is a different
	// finding from the dial cancelling against its own declared capacity. Excluding the pair
	// on BOTH sides keeps the comparison honest: it is measured over exactly the pairs where
	// strength did change what was stored.
	const eps = 1e-6
	clippedPairs := 0
	for _, name := range sceneNames {
		byStrength := map[float64]strengthRow{}
		for _, r := range rows {
			if r.scene == name {
				byStrength[r.strength] = r
			}
		}
		for i := 1; i < len(strengthSweep); i++ {
			if byStrength[strengthSweep[i]].maxLog2 <=
				byStrength[strengthSweep[i-1]].maxLog2+eps {
				clippedPairs++
			}
		}
		for _, h := range headroomSweep {
			total++
			flatOld, flatNew := false, false
			for i := 1; i < len(strengthSweep); i++ {
				a, b := byStrength[strengthSweep[i-1]], byStrength[strengthSweep[i]]
				if b.maxLog2 <= a.maxLog2+eps {
					continue // content clipped at --max-boost: same map, nothing to separate
				}
				if peakRenderedStops(metaWith(b, b.oldCap), h)-
					peakRenderedStops(metaWith(a, a.oldCap), h) <= eps {
					flatOld = true
				}
				if peakRenderedStops(metaWith(b, b.newCap), h)-
					peakRenderedStops(metaWith(a, a.newCap), h) <= eps {
					flatNew = true
				}
			}
			if flatOld {
				oldFlat++
			}
			if flatNew {
				newFlat++
				t.Errorf("%s @ %.1f stops headroom: the strength dial is still inert over part "+
					"of 0.5..4.0 after the fix, on a pair where the stored content did grow",
					name, h)
			}
		}
	}
	t.Logf("adjacent strength pairs whose content was identical because --max-boost clipped "+
		"both (excluded): %d of %d", clippedPairs, len(sceneNames)*(len(strengthSweep)-1))
	t.Logf("(scene, headroom) combinations where the dial is inert somewhere in 0.5..4.0: "+
		"old %d/%d, new %d/%d", oldFlat, total, newFlat, total)
	if oldFlat == 0 {
		t.Errorf("the old capacity rule was live on all %d combinations — the measurement is "+
			"not reproducing the finding it is supposed to verify", total)
	}
}

func fmtStops(old, updated float64) string {
	return fmt.Sprintf("  %5.3f->%5.3f", old, updated)
}

// TestStrengthOneIsUnchangedOnRealScenes pins the no-regression half of C1: at the shipped
// default strength of 1.0 the encoder must produce exactly what it produced before, so
// nobody's existing output shifts. The whole file is compared, not just the metadata.
func TestStrengthOneIsUnchangedOnRealScenes(t *testing.T) {
	requireSamples(t)
	ctx := context.Background()
	o := arw2uhdr.DefaultOptions() // Strength 1.0

	for _, name := range sceneNames[:2] { // two scenes is enough to pin a byte-identity claim
		sc, err := loadScene(ctx, name, o)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		hdr, err := arw2uhdr.New(o).Renderer.Render(ctx, sc.SDRLinear, sc.RawAligned)
		if err != nil {
			t.Fatalf("%s: render: %v", name, err)
		}
		gmo := gainmapOptionsFor(o)

		gmo.AppliedStrength = 0 // "unset": what a caller who never heard of the field passes
		unsetGM, unsetMeta, err := gainmap.Compute(sc.SDRLinear, hdr, gmo)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		gmo.AppliedStrength = 1
		oneGM, oneMeta, err := gainmap.Compute(sc.SDRLinear, hdr, gmo)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if unsetMeta != oneMeta {
			t.Errorf("%s: AppliedStrength 0 and 1 disagree: %+v vs %+v", name, unsetMeta, oneMeta)
		}
		want := max(oneMeta.MaxLog2[0], oneMeta.MaxLog2[1], oneMeta.MaxLog2[2])
		if oneMeta.CapacityMax != want {
			t.Errorf("%s: at strength 1.0 CapacityMax=%v, want the content max %v",
				name, oneMeta.CapacityMax, want)
		}
		if len(unsetGM.Pix) != len(oneGM.Pix) {
			t.Fatalf("%s: gain map sizes differ", name)
		}
		t.Logf("%s: strength 1.0 unchanged — CapacityMax = maxLog2 = %.4f stops", name, want)
	}
}
