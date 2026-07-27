package specmeasure

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	arw2uhdr "github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// isoScene is the capture the container-format checks run on. One real 20 MP conversion is
// enough to prove a byte layout; the sweep across all seven belongs to the strength
// measurement, where the numbers differ per scene.
const isoScene = "DSC01617"

// encodeScene runs the real pipeline for one capture and returns the finished Ultra HDR
// bytes together with the metadata that went into them, so a reader's report can be checked
// against what was actually encoded rather than against a hard-coded expectation.
func encodeScene(t *testing.T, o arw2uhdr.Options, eo ultrahdr.Options) ([]byte, gainmap.Metadata) {
	t.Helper()
	ctx := context.Background()
	sc, err := loadScene(ctx, isoScene, o)
	if err != nil {
		t.Fatalf("%s: %v", isoScene, err)
	}
	hdr, err := arw2uhdr.New(o).Renderer.Render(ctx, sc.SDRLinear, sc.RawAligned)
	if err != nil {
		t.Fatalf("%s: render: %v", isoScene, err)
	}
	gmo := gainmapOptionsFor(o)
	gmo.AppliedStrength = o.Strength
	gm, meta, err := gainmap.Compute(sc.SDRLinear, hdr, gmo)
	if err != nil {
		t.Fatalf("%s: gainmap: %v", isoScene, err)
	}
	out, err := ultrahdr.Encode(sc.BaseJPEG, gm, meta, eo)
	if err != nil {
		t.Fatalf("%s: encode: %v", isoScene, err)
	}
	return out, meta
}

// requireScene skips unless the one capture these checks need is on disk.
func requireScene(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("real-data measurement: decoding a 20 MP raw is too slow for -short")
	}
	arw, jpg := samplePaths(isoScene)
	for _, p := range []string{arw, jpg} {
		if _, err := os.Stat(p); err != nil {
			t.Skipf("sample %s not present", p)
		}
	}
}

// ultrahdrApp locates libultrahdr's reference demo binary, or "" if it is not available.
// ARW2UHDR_ULTRAHDR_APP overrides the search; otherwise PATH is consulted. Nothing in the
// build depends on it — it is here so that when it *is* present, the claim "libultrahdr can
// read our output" is measured against libultrahdr rather than asserted.
func ultrahdrApp() string {
	if p := os.Getenv("ARW2UHDR_ULTRAHDR_APP"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		return ""
	}
	p, err := exec.LookPath("ultrahdr_app")
	if err != nil {
		return ""
	}
	return p
}

// probeMetadata runs `ultrahdr_app -m 1 -P` and parses the gain-map metadata it prints.
// Its values are linear (content boost, capacity), not log2. An error return carries the
// tool's own diagnostic, which is the interesting part when it refuses a file.
func probeMetadata(t *testing.T, app, path string) (map[string][]float64, string, error) {
	t.Helper()
	out, err := exec.Command(app, "-m", "1", "-P", "-j", path).CombinedOutput()
	text := string(out)
	if err != nil {
		return nil, text, err
	}
	if !strings.Contains(text, "GainMap Metadata:") {
		return nil, text, errNoMetadata
	}
	vals := map[string][]float64{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "--") {
			continue
		}
		fields := strings.Fields(line)
		key := strings.TrimPrefix(fields[0], "--")
		for _, f := range fields[1:] {
			v, err := strconv.ParseFloat(f, 64)
			if err != nil {
				t.Fatalf("ultrahdr_app printed %q for %s, which is not a number", f, key)
			}
			vals[key] = append(vals[key], v)
		}
	}
	return vals, text, nil
}

// errNoMetadata marks "the tool ran but reported no gain-map metadata".
var errNoMetadata = errNoMetadataType{}

type errNoMetadataType struct{}

func (errNoMetadataType) Error() string { return "ultrahdr_app reported no gain-map metadata" }

// TestLibUltraHDRReadsRGBGainMap is the verification for the ISO 21496-1 segment, and the
// demonstration of the parser divergence it exists to bridge.
//
// The default gain map is per-channel, which hdrgm XMP can only express as rdf:Seq elements,
// and libultrahdr's XMP reader sees attributes only. So the same conversion is encoded twice
// — once with the ISO segment, once without — and both are handed to libultrahdr's own demo
// binary. Without the segment it must fail; with it, it must read back the values that were
// encoded, to within the precision it prints them at.
func TestLibUltraHDRReadsRGBGainMap(t *testing.T) {
	requireScene(t)
	app := ultrahdrApp()
	if app == "" {
		t.Skip("ultrahdr_app not found; set ARW2UHDR_ULTRAHDR_APP to the libultrahdr demo binary")
	}

	o := arw2uhdr.DefaultOptions() // GainMapRGB: the case that needs the ISO segment
	if o.GainMap != arw2uhdr.GainMapRGB {
		t.Fatalf("this measurement assumes the RGB gain map is the default; it is %v", o.GainMap)
	}

	withISO, meta := encodeScene(t, o, ultrahdr.DefaultOptions())
	noISO := ultrahdr.DefaultOptions()
	noISO.NoISO21496 = true
	withoutISO, _ := encodeScene(t, o, noISO)

	dir := t.TempDir()
	pathWith := filepath.Join(dir, "with_iso.jpg")
	pathWithout := filepath.Join(dir, "without_iso.jpg")
	for _, f := range []struct {
		path string
		data []byte
	}{{pathWith, withISO}, {pathWithout, withoutISO}} {
		if err := os.WriteFile(f.path, f.data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// The negative control. If this ever starts passing, the divergence has been fixed
	// upstream and the ISO segment is no longer load-bearing for compatibility.
	if _, text, err := probeMetadata(t, app, pathWithout); err == nil {
		t.Errorf("libultrahdr read the XMP-only RGB gain map, which it is not supposed to be "+
			"able to do; the segment may no longer be needed. Output:\n%s", text)
	} else {
		t.Logf("without the ISO segment, libultrahdr v1.4.0 says: %s", strings.TrimSpace(text))
	}

	vals, text, err := probeMetadata(t, app, pathWith)
	if err != nil {
		t.Fatalf("libultrahdr rejected the file with the ISO segment: %v\n%s", err, text)
	}
	t.Logf("libultrahdr read our ISO 21496-1 segment:\n%s", strings.TrimSpace(text))

	// libultrahdr prints linear content boosts; the metadata holds log2 of them. Its
	// output carries six significant digits, so ~1e-5 stops is the floor on agreement.
	const tol = 1e-4
	cmp := func(what string, want, gotLinear float64) {
		t.Helper()
		got := math.Log2(gotLinear)
		if math.Abs(got-want) > tol {
			t.Errorf("%s: encoded %.6f stops, libultrahdr read %.6f stops (linear %g)",
				what, want, got, gotLinear)
		}
	}
	for _, k := range []string{"maxContentBoost", "minContentBoost", "hdrCapacityMax", "hdrCapacityMin"} {
		if len(vals[k]) == 0 {
			t.Fatalf("ultrahdr_app printed no %s", k)
		}
	}
	if n := len(vals["maxContentBoost"]); n != 3 {
		t.Errorf("libultrahdr read %d channels of maxContentBoost, want 3 — the per-channel "+
			"values are the whole point of the segment", n)
	}
	for c, v := range vals["maxContentBoost"] {
		cmp("MaxLog2["+strconv.Itoa(c)+"]", meta.MaxLog2[c], v)
	}
	for c, v := range vals["minContentBoost"] {
		cmp("MinLog2["+strconv.Itoa(c)+"]", meta.MinLog2[c], v)
	}
	cmp("CapacityMax", meta.CapacityMax, vals["hdrCapacityMax"][0])
	cmp("CapacityMin", meta.CapacityMin, vals["hdrCapacityMin"][0])
	// gamma and the offsets are linear in both representations.
	for c, v := range vals["gamma"] {
		if math.Abs(v-meta.Gamma[c]) > tol {
			t.Errorf("Gamma[%d]: encoded %v, libultrahdr read %v", c, meta.Gamma[c], v)
		}
	}
	for c, v := range vals["offsetSdr"] {
		if math.Abs(v-meta.OffsetSDR[c]) > tol {
			t.Errorf("OffsetSDR[%d]: encoded %v, libultrahdr read %v", c, meta.OffsetSDR[c], v)
		}
	}
	for c, v := range vals["offsetHdr"] {
		if math.Abs(v-meta.OffsetHDR[c]) > tol {
			t.Errorf("OffsetHDR[%d]: encoded %v, libultrahdr read %v", c, meta.OffsetHDR[c], v)
		}
	}
}

// TestCompatibilityReportMatchesReality checks the report against the two real encodings the
// pipeline can produce: a per-channel map (element-form XMP, needs the ISO segment) and a
// luminance map (attribute-form XMP, readable by everything).
func TestCompatibilityReportMatchesReality(t *testing.T) {
	requireScene(t)

	rgb := arw2uhdr.DefaultOptions()
	lum := arw2uhdr.DefaultOptions()
	lum.GainMap = arw2uhdr.GainMapLuminance

	for _, tc := range []struct {
		name    string
		opts    arw2uhdr.Options
		iso     bool
		form    ultrahdr.PropForm
		luhdr   bool // libultrahdr >= 1.4.0
		luhdrX  bool // libultrahdr's XMP path alone
		warning string
	}{
		{"rgb+iso", rgb, true, ultrahdr.PropElement, true, false, ultrahdr.WarnElementOnlyXMPWithISO},
		{"rgb-no-iso", rgb, false, ultrahdr.PropElement, false, false, ultrahdr.WarnElementOnlyXMP},
		{"luminance+iso", lum, true, ultrahdr.PropAttribute, true, true, ""},
		{"luminance-no-iso", lum, false, ultrahdr.PropAttribute, true, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eo := ultrahdr.DefaultOptions()
			eo.NoISO21496 = !tc.iso
			data, _ := encodeScene(t, tc.opts, eo)
			c, err := ultrahdr.VerifyReport(data)
			if err != nil {
				t.Fatalf("VerifyReport: %v", err)
			}
			t.Log(c)
			if c.XMPForm != tc.form {
				t.Errorf("XMPForm = %v, want %v", c.XMPForm, tc.form)
			}
			if c.HasISO21496 != tc.iso {
				t.Errorf("HasISO21496 = %v, want %v", c.HasISO21496, tc.iso)
			}
			if !c.Skia {
				t.Error("Skia = false: every encoding this pipeline produces is Skia-readable")
			}
			if c.LibUltraHDR != tc.luhdr {
				t.Errorf("LibUltraHDR = %v, want %v", c.LibUltraHDR, tc.luhdr)
			}
			if c.LibUltraHDRXMP != tc.luhdrX {
				t.Errorf("LibUltraHDRXMP = %v, want %v", c.LibUltraHDRXMP, tc.luhdrX)
			}
			if c.Warning != tc.warning {
				t.Errorf("Warning = %q, want %q", c.Warning, tc.warning)
			}
		})
	}
}
