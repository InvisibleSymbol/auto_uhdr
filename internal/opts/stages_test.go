package opts

import (
	"testing"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/hdrbuild"
	"github.com/invis/arw2uhdr/internal/raw"
	"github.com/invis/arw2uhdr/internal/sonylens"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// The shipped configuration is raw-boost mode. hdrbuild's own DefaultOptions() is NOT the
// shipped configuration (it still returns ModeHighlight), which is exactly the trap four
// tools fell into: a tool built on hdrbuild.DefaultOptions() renders a pipeline the
// product no longer runs.
func TestHDRBuildShippedDefaultIsRawBoost(t *testing.T) {
	got := HDRBuild(arw2uhdr.DefaultOptions())
	if got.Mode != hdrbuild.ModeRawBoost {
		t.Fatalf("shipped mode = %v, want ModeRawBoost (%v)", got.Mode, hdrbuild.ModeRawBoost)
	}
	if hdrbuild.DefaultOptions().Mode == got.Mode {
		t.Fatal("hdrbuild.DefaultOptions() now matches the shipped mode; " +
			"this guard (and half the reason this package exists) needs revisiting")
	}
}

func TestHDRBuildCarriesEveryDial(t *testing.T) {
	// Deliberately non-default values in every field so a dropped assignment shows up.
	o := arw2uhdr.DefaultOptions()
	o.Mode = arw2uhdr.HDRRaw
	o.Strength, o.Threshold, o.RampWidth, o.MaxBoost = 1.25, 0.4, 0.2, 2.5
	o.Chroma, o.ChromaTrack, o.BoostCurve, o.RawLift = 0.75, true, 0.6, 0.9

	got := HDRBuild(o)
	for _, c := range []struct {
		name     string
		got, exp float64
	}{
		{"Strength", got.Strength, o.Strength},
		{"Threshold", got.Threshold, o.Threshold},
		{"RampWidth", got.RampWidth, o.RampWidth},
		{"MaxBoostStops", got.MaxBoostStops, o.MaxBoost},
		{"ChromaStrength", got.ChromaStrength, o.Chroma},
		{"BoostCurve", got.BoostCurve, o.BoostCurve},
		{"SynthLift", got.SynthLift, o.RawLift},
	} {
		if c.got != c.exp {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.exp)
		}
	}
	if !got.ChromaTrack {
		t.Error("ChromaTrack not carried through")
	}
}

func TestHDRBuildModeMapping(t *testing.T) {
	cases := []struct {
		in   arw2uhdr.HDRMode
		want hdrbuild.Mode
	}{
		{arw2uhdr.HDRRaw, hdrbuild.ModeRawBoost},
		{arw2uhdr.HDRHighlight, hdrbuild.ModeHighlight},
		{arw2uhdr.HDRDevelop, hdrbuild.ModeDevelop},
	}
	for _, c := range cases {
		if got := HDRBuild(withMode(c.in)).Mode; got != c.want {
			t.Errorf("HDRBuild(mode %v).Mode = %v, want %v", c.in, got, c.want)
		}
	}
	// Every spelling the CLI accepts has to reach a mode the mirror knows; an enum value
	// with no case in the switch lands on ModeHighlight, silently.
	for _, m := range Modes.Values() {
		if m != arw2uhdr.HDRHighlight && HDRBuild(withMode(m)).Mode == hdrbuild.ModeHighlight {
			t.Errorf("--hdr-mode %q fell through to ModeHighlight", Modes.Name(m))
		}
	}
}

func withMode(m arw2uhdr.HDRMode) arw2uhdr.Options {
	o := arw2uhdr.DefaultOptions()
	o.Mode = m
	return o
}

func TestRawMirrorsTheLibraryDecodeSetup(t *testing.T) {
	got := Raw(arw2uhdr.DefaultOptions())
	if !got.Linear {
		t.Error("Linear = false; the gain-map maths needs a scene-linear decode")
	}
	if got.Highlight != 2 {
		t.Errorf("Highlight = %d, want 2 (blend, for maximum recovery range)", got.Highlight)
	}
	if got.Demosaic != raw.DemosaicAHD {
		t.Errorf("Demosaic = %d, want AHD (%d)", got.Demosaic, raw.DemosaicAHD)
	}
	if got.HalfSize {
		t.Error("HalfSize = true; the library decodes full size")
	}
	// Fields Raw does not touch must keep the raw package's own defaults — including the
	// vendor inset crop, which is what aligns the decode with the camera JPEG's coverage.
	// Restating any of them here would be a second place to update.
	def := raw.DefaultOpts()
	def.Linear, def.Highlight, def.Demosaic = got.Linear, got.Highlight, got.Demosaic
	if got != def {
		t.Errorf("Raw() changed a field beyond Linear/Highlight/Demosaic:\n got %+v\nwant %+v", got, def)
	}
}

func TestLibRawDemosaicMapping(t *testing.T) {
	cases := []struct {
		in   arw2uhdr.Demosaic
		want int
	}{
		{arw2uhdr.DemosaicAHD, raw.DemosaicAHD},
		{arw2uhdr.DemosaicDCB, raw.DemosaicDCB},
		{arw2uhdr.DemosaicDHT, raw.DemosaicDHT},
		{arw2uhdr.DemosaicVNG, raw.DemosaicVNG},
		{arw2uhdr.DemosaicPPG, raw.DemosaicPPG},
		{arw2uhdr.DemosaicLinear, raw.DemosaicLinear},
		{arw2uhdr.Demosaic(99), raw.DemosaicAHD}, // out of range falls back, never panics
	}
	seen := map[int]bool{}
	for _, c := range cases {
		got := LibRawDemosaic(c.in)
		if got != c.want {
			t.Errorf("LibRawDemosaic(%v) = %d, want %d", c.in, got, c.want)
		}
		seen[got] = true
	}
	// Six distinct algorithms must map to six distinct LibRaw ids; a copy/paste slip
	// that aliased two of them would silently demosaic with the wrong one.
	if len(seen) != 6 {
		t.Errorf("mapping collapsed to %d distinct LibRaw ids, want 6", len(seen))
	}
	if len(Demosaics.Values()) != 6 {
		t.Errorf("--demosaic spells %d algorithms but the mapping covers 6", len(Demosaics.Values()))
	}
	if Raw(withDemosaic(arw2uhdr.DemosaicDHT)).Demosaic != raw.DemosaicDHT {
		t.Error("Raw() ignores Options.Demosaic")
	}
}

func withDemosaic(d arw2uhdr.Demosaic) arw2uhdr.Options {
	o := arw2uhdr.DefaultOptions()
	o.Demosaic = d
	return o
}

func TestWarpFollowsLensAndVignetting(t *testing.T) {
	o := arw2uhdr.DefaultOptions()
	got := Warp(o)
	if got.CropScale != 1.0 {
		t.Errorf("CropScale = %v, want 1.0 (the corrected frame keeps its full extent)", got.CropScale)
	}
	if !got.ApplyCA {
		t.Error("ApplyCA = false; the shipped default is distortion+ca")
	}
	if got.ApplyVignetting {
		t.Error("ApplyVignetting = true; the shipped default leaves vignetting off")
	}

	o.Lens = arw2uhdr.LensDistortion
	if Warp(o).ApplyCA {
		t.Error("--lens distortion still applied the CA correction")
	}
	o.Vignetting = true
	if !Warp(o).ApplyVignetting {
		t.Error("--vignetting did not reach the warp config")
	}

	// LensOff is the case a caller must not read off this config: the library never
	// constructs the corrector, so an inert-looking WarpConfig is not what disables it.
	o.Lens = arw2uhdr.LensOff
	if Warp(o).ApplyCA {
		t.Error("LensOff produced ApplyCA; the mapping should follow LensDistortionCA only")
	}
}

func TestGainMapMirrorsTheShippedMap(t *testing.T) {
	o := arw2uhdr.DefaultOptions()
	got := GainMap(o)
	if !got.MultiChannel {
		t.Error("MultiChannel = false; the shipped default is an RGB gain map")
	}
	if got.NeutralizeHighlights {
		t.Error("NeutralizeHighlights = true; the shipped default leaves it off (NoNeutralize)")
	}
	if got.MaxBoostStops != o.MaxBoost || got.ScaleFactor != o.GainMapScale {
		t.Errorf("MaxBoostStops/ScaleFactor = %v/%d, want %v/%d",
			got.MaxBoostStops, got.ScaleFactor, o.MaxBoost, o.GainMapScale)
	}

	o.GainMap = arw2uhdr.GainMapLuminance
	o.NoNeutralize = false
	o.GainMapScale = 4
	got = GainMap(o)
	if got.MultiChannel {
		t.Error("GainMapLuminance still produced a multi-channel map")
	}
	if !got.NeutralizeHighlights {
		t.Error("NoNeutralize=false did not enable neutralization")
	}
	if got.ScaleFactor != 4 {
		t.Errorf("ScaleFactor = %d, want 4", got.ScaleFactor)
	}
	if def := gainmap.DefaultOptions(); got.Gamma != def.Gamma || got.OffsetSDR != def.OffsetSDR {
		t.Error("GainMap() perturbed the gain-map encoding parameters")
	}
}

// AppliedStrength is the one field where mirroring the library is a bug in both places:
// --strength scales the HDR rendition, then the gain map re-derives its own capacity from
// the result and the extra push cancels out. The library does not set it, so this package
// does not either — tools must render what ships. This test fails the moment the library
// wires it up, which is the moment the mirror has to follow.
func TestGainMapLeavesAppliedStrengthAloneUntilTheLibraryDoes(t *testing.T) {
	o := arw2uhdr.DefaultOptions()
	o.Strength = 2.0
	got, def := GainMap(o).AppliedStrength, gainmap.DefaultOptions().AppliedStrength
	if got != def {
		t.Fatalf("AppliedStrength = %v, want gainmap's default %v", got, def)
	}
	if got == o.Strength {
		t.Fatalf("AppliedStrength now equals --strength (%v); if options.go started wiring "+
			"it, GainMap must too, and this guard should become the opposite assertion", o.Strength)
	}
}

func TestEncodeHonoursGainMapQuality(t *testing.T) {
	o := arw2uhdr.DefaultOptions()
	if got, want := Encode(o).GainMapQuality, ultrahdr.DefaultOptions().GainMapQuality; got != want {
		t.Errorf("default GainMapQuality = %d, want %d", got, want)
	}
	o.GainMapQuality = 30
	if got := Encode(o).GainMapQuality; got != 30 {
		t.Errorf("GainMapQuality = %d, want 30", got)
	}
	// 0 means "unset" and must not reach the encoder as a quality.
	o.GainMapQuality = 0
	if got, want := Encode(o).GainMapQuality, ultrahdr.DefaultOptions().GainMapQuality; got != want {
		t.Errorf("GainMapQuality 0 gave %d, want the package default %d", got, want)
	}
}

// Several tools used to pass sonylens.DefaultWarp() where the library passes warpConfig().
// The two agree for the shipped defaults, which is why the substitution went unnoticed —
// but DefaultWarp() is a constant and Warp() is a function of the options, so it answers
// only for the one configuration. Anything the user asks for is its own answer.
func TestDefaultWarpAnswersForOneConfigurationOnly(t *testing.T) {
	o := arw2uhdr.DefaultOptions()
	if got, pkg := Warp(o), sonylens.DefaultWarp(); got != pkg {
		t.Errorf("shipped warp %+v no longer matches sonylens.DefaultWarp() %+v; that is "+
			"allowed, but every tool must now be reading opts.Warp", got, pkg)
	}
	for _, c := range []struct {
		what string
		set  func(*arw2uhdr.Options)
	}{
		{"--lens distortion", func(o *arw2uhdr.Options) { o.Lens = arw2uhdr.LensDistortion }},
		{"--vignetting", func(o *arw2uhdr.Options) { o.Vignetting = true }},
	} {
		mod := arw2uhdr.DefaultOptions()
		c.set(&mod)
		if Warp(mod) == sonylens.DefaultWarp() {
			t.Errorf("%s made no difference against sonylens.DefaultWarp()", c.what)
		}
	}
}
