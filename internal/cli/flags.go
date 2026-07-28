package cli

import (
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/opts"
)

// Numeric flag bounds. Every one is derived from what the pipeline actually does with the
// value downstream, so that a rejected value is one the code would otherwise have silently
// clamped, silently ignored, or turned into a degenerate result.
const (
	// maxStops is the first boost, in stops, the float32 HDR pixel cannot hold:
	// float32(math.Exp2(128)) measures as +Inf while 127.999 is finite. hdrbuild writes
	// out.Pix as []float32, so 128 stops is unrepresentable no matter which knob got there.
	maxStops = 128.0
	// maxBoostCurve: logBoostCurve is maxStops*log1p(b*t)/log1p(b). Measured at maxStops=3,
	// b=1e6 already maps a gain 1% of the ceiling to 2.000 stops (67% of it) — the curve is a
	// step well before this; past it the value only creeps toward its b->inf limit (2.98 at 1e300).
	maxBoostCurve = 1e6
	// maxGainMapScale: gain-map dimensions are (W+sf-1)/sf. Measured at W=8000: sf=65536 already
	// gives a 1x1 map, and near math.MaxInt the W+sf-1 rounding overflows to a 0x0 one.
	maxGainMapScale = 1 << 16
	// maxJobs bounds the batch worker pool. It is a typo guard, not the memory guard -- that
	// is memory.go's job, and it is a warning rather than a cap for the reasons written down
	// on jobMemoryWarning. This exists so that `-j 100000` cannot size a pool of goroutines
	// no machine could ever run before the warning has a chance to be read.
	maxJobs = 1024
)

// convertFlags holds the conversion knobs shared by the convert and batch commands.
type convertFlags struct {
	hdrMode   string
	strength  float64
	threshold float64
	rampWidth float64
	maxBoost  float64

	gainmap    string
	gmQuality  int
	gmScale    int
	neutralize bool

	sourceSpace string
	baseFix     bool

	demosaic    string
	lens        string
	vignetting  bool
	noRegister  bool
	chroma      float64
	chromaTrack bool
	boostCurve  float64
	rawLift     float64

	verbose bool

	// fs is the set the flags were registered on, kept so options() can ask flag.Visit which
	// flags the user actually typed. Comparing a value against its default cannot answer that:
	// `--chroma 0.3` is explicit and identical to the default.
	fs *flag.FlagSet
}

// warnOut receives "this flag cannot take effect" notices. A variable so tests can capture them.
var warnOut io.Writer = os.Stderr

// explicit reports the flags the user actually set on the command line.
func (c *convertFlags) explicit() map[string]bool {
	set := map[string]bool{}
	if c.fs == nil {
		return set
	}
	c.fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}

// warnNoOpFlags prints a warning for each flag the user explicitly set that the resolved
// Options cannot act on. These combinations used to be accepted in total silence, so the flag
// looked applied and the output looked like what was asked for.
func (c *convertFlags) warnNoOpFlags(o arw2uhdr.Options) {
	set := c.explicit()
	warn := func(name, because string) {
		if set[name] {
			_, _ = fmt.Fprintf(warnOut, "arw2uhdr: warning: --%s has no effect %s\n", name, because)
		}
	}
	if o.Lens == arw2uhdr.LensOff {
		// embeddedLensCorrector is constructed with enabled: o.Lens != LensOff and returns the
		// image untouched, so warpConfig().ApplyVignetting is never consulted.
		warn("vignetting", "with --lens off (the corrector is skipped entirely)")
	}
	if o.GainMap == arw2uhdr.GainMapLuminance {
		// gainmap.Compute only takes the NeutralizeHighlights branch when MultiChannel is set.
		warn("neutralize", "with --gainmap single (neutralization is an RGB-gain-map step)")
	}
	if o.Mode != arw2uhdr.HDRRaw {
		// ChromaStrength, ChromaTrack, BoostCurve and SynthLift are read only inside
		// hdrbuild's ModeRawBoost branch.
		for _, name := range []string{"chroma", "chroma-track", "boost-curve", "raw-lift"} {
			warn(name, "outside --hdr-mode raw")
		}
	}
}

// RegisterConvertFlags adds the shared convert/batch conversion knobs to fs and returns a resolver
// that produces the Options once fs has been parsed. It lets other commands (e.g. tools/showcase)
// accept the exact same conversion flags without duplicating their definitions.
func RegisterConvertFlags(fs *flag.FlagSet) func() (arw2uhdr.Options, error) {
	c := &convertFlags{}
	c.register(fs)
	return c.options
}

// The enum flags take their default value, their default's spelling and their list of
// alternatives from the shared tables in internal/opts, so `--hdr-mode` cannot advertise a
// default the library does not ship, and a spelling the CLI accepts cannot be one a tool
// under tools/ rejects. Only the prose after the list is this package's own.
func (c *convertFlags) register(fs *flag.FlagSet) {
	c.fs = fs
	d := arw2uhdr.DefaultOptions()
	fs.StringVar(&c.hdrMode, "hdr-mode", opts.Modes.Name(d.Mode), opts.Modes.List())
	fs.Float64Var(&c.strength, "strength", d.Strength,
		"boost scale; raw mode: multiplier on the measured RAW/JPEG gain (1 = as measured), highlight mode: stops at the plateau. 0 = no boost in both")
	fs.Float64Var(&c.threshold, "threshold", d.Threshold, "SDR luma where the boost ramp begins (lower = more of the image)")
	fs.Float64Var(&c.rampWidth, "ramp-width", d.RampWidth, "luma span over which the boost reaches full strength")
	fs.Float64Var(&c.maxBoost, "max-boost", d.MaxBoost, "ceiling on total boost, stops (soft shoulder)")
	fs.StringVar(&c.gainmap, "gainmap", opts.GainMaps.Name(d.GainMap), opts.GainMaps.List()+" (rgb is a per-channel colour gain map)")
	fs.IntVar(&c.gmQuality, "gainmap-quality", d.GainMapQuality, "gain map JPEG quality 1-100")
	fs.IntVar(&c.gmScale, "gainmap-scale", d.GainMapScale, "gain map downsample factor per dimension (1 = full res)")
	fs.BoolVar(&c.neutralize, "neutralize", false, "neutralize per-channel colour in clipped highlights (RGB gain map)")
	fs.StringVar(&c.sourceSpace, "source-space", opts.Spaces.Name(d.SourceSpace),
		opts.Spaces.List()+" (colour space of the base JPEG's pixels; unknown reads it from the file's ICC profile or EXIF)")
	fs.BoolVar(&c.baseFix, "base-fix", false,
		"rebuild the SDR base's clipped highlights from the raw (+38-40% wall clock, and re-encodes the base JPEG, dropping its APP2/MPF segments)")
	fs.StringVar(&c.demosaic, "demosaic", opts.Demosaics.Name(d.Demosaic), opts.Demosaics.List())
	fs.StringVar(&c.lens, "lens", opts.Lenses.Name(d.Lens), opts.Lenses.List())
	fs.BoolVar(&c.vignetting, "vignetting", false,
		"apply Sony's radial vignetting profile to the raw; the camera JPEG already has it, so this double-corrects by +0.43 to +0.81 stops at the corner")
	fs.BoolVar(&c.noRegister, "no-register", false, "skip residual registration (debug)")
	fs.Float64Var(&c.chroma, "chroma", d.Chroma, "raw mode RGB gain saturation 0..1 (0 = neutral, 1 = full per-channel)")
	fs.BoolVar(&c.chromaTrack, "chroma-track", d.ChromaTrack, "ramp --chroma with JPEG brightness (peak in clipped highlights)")
	fs.Float64Var(&c.boostCurve, "boost-curve", d.BoostCurve, "raw mode: log-shape the boost, lifting mid-highlights toward the ceiling (0 = linear)")
	fs.Float64Var(&c.rawLift, "raw-lift", d.RawLift, "raw mode: synthetic luma lift in stops on top of recovery, brightens unclipped mid-highlights (0 = off)")
	fs.BoolVar(&c.verbose, "v", false, "verbose progress to stderr")
}

// checkRange rejects v when it falls outside [lo, hi], treating either end as exclusive when
// asked. NaN is rejected explicitly because every comparison against it is false — and
// strconv.ParseFloat, which flag.Float64Var uses, happily accepts "NaN" and "Inf".
func checkRange(name string, v, lo, hi float64, loOpen, hiOpen bool) error {
	span := fmt.Sprintf("%g, %g", lo, hi)
	if loOpen {
		span = "(" + span
	} else {
		span = "[" + span
	}
	if hiOpen {
		span += ")"
	} else {
		span += "]"
	}
	if math.IsNaN(v) {
		return usageErr("--%s is not a number: must be in %s", name, span)
	}
	if v < lo || (loOpen && v == lo) || v > hi || (hiOpen && v == hi) {
		return usageErr("--%s %g out of range: must be in %s", name, v, span)
	}
	return nil
}

// validateRanges rejects out-of-range numeric flags with a usage error rather than letting the
// pipeline clamp them into something the user did not ask for and never hear about it. The
// bound constants above carry the derivation; the comments here name the clamp being replaced.
func (c *convertFlags) validateRanges() error {
	for _, ck := range []struct {
		name           string
		v, lo, hi      float64
		loOpen, hiOpen bool
	}{
		// hdrbuild floors negatives with math.Max(o.Strength, 0), so a negative is silently 0.
		// In highlight mode the value is stops, hence the float32 ceiling.
		{"strength", c.strength, 0, maxStops, false, true},
		// Threshold is compared against SDR luma, which linearizeSRGB puts in [0,1]. Measured
		// gate values: at threshold -1 the gate is 1 even at luma 0 (pure black boosted); at 1.0
		// and above it is 0 everywhere, which is the documented "off" and stays legal.
		{"threshold", c.threshold, 0, 1, false, false},
		// A span in that same [0,1] luma domain; a span wider than the domain never completes.
		// Negatives put rampHi below Threshold, which xmath.Smoothstep degenerates to exactly
		// the rampWidth == 0 step (measured: Smoothstep(0.5,0.1,0.6) == Smoothstep(0.5,0.5,0.6)).
		{"ramp-width", c.rampWidth, 0, 1, false, false},
		// 0 makes softShoulder pin every pixel to 2^0 = 1.0 while gainmap.Compute reads 0 as
		// "derive the cap from the data" — two different meanings for one value. Negatives invert
		// xmath.Clamp's bounds (measured: Clamp(2, 0, -1) == -1), i.e. they darken.
		{"max-boost", c.maxBoost, 0, maxStops, true, true},
		// hdrbuild applies xmath.Clamp01 to it, so anything outside [0,1] is silently clamped.
		{"chroma", c.chroma, 0, 1, false, false},
		// logBoostCurve is the identity for b <= 0, so a negative is silently "off".
		{"boost-curve", c.boostCurve, 0, maxBoostCurve, false, false},
		// Stops added straight to the boost exponent. Negatives are discarded by the gain map's
		// MinLog2 = 0 floor (Clamp01 in encodeGain), so they cannot darken but do nothing.
		{"raw-lift", c.rawLift, 0, maxStops, false, true},
	} {
		if err := checkRange(ck.name, ck.v, ck.lo, ck.hi, ck.loOpen, ck.hiOpen); err != nil {
			return err
		}
	}
	// gainmap.Compute silently raises ScaleFactor < 1 to 1.
	if c.gmScale < 1 || c.gmScale > maxGainMapScale {
		return usageErr("--gainmap-scale %d out of range: must be in [1, %d]", c.gmScale, maxGainMapScale)
	}
	// image/jpeg clips Quality to [1,100] (writer.go), and ultrahdr.Encode replaces <= 0 with 90.
	if c.gmQuality < 1 || c.gmQuality > 100 {
		return usageErr("--gainmap-quality %d out of range: must be in [1, 100]", c.gmQuality)
	}
	return nil
}

// parseEnum resolves one enum flag against its shared vocabulary table.
//
// The table's own error names the option in prose ("unknown hdr mode ..."), which is right
// for a tool that parses a value from somewhere other than a flag; on a command line the
// flag is the thing to name. So this restates that part rather than stacking the two — but
// the accepted spellings still come from the table and are written down nowhere else.
func parseEnum[T comparable](name string, table opts.Names[T], v string) (T, error) {
	got, err := table.Parse(v)
	if err != nil {
		return got, usageErr("unknown --%s %q (%s)", name, v, table.List())
	}
	return got, nil
}

func (c *convertFlags) options() (arw2uhdr.Options, error) {
	o := arw2uhdr.DefaultOptions()

	if err := c.validateRanges(); err != nil {
		return o, err
	}

	var err error
	if o.Mode, err = parseEnum("hdr-mode", opts.Modes, c.hdrMode); err != nil {
		return o, err
	}
	o.Strength, o.Threshold, o.RampWidth, o.MaxBoost = c.strength, c.threshold, c.rampWidth, c.maxBoost

	if o.GainMap, err = parseEnum("gainmap", opts.GainMaps, c.gainmap); err != nil {
		return o, err
	}
	o.GainMapQuality, o.GainMapScale = c.gmQuality, c.gmScale

	if o.Demosaic, err = parseEnum("demosaic", opts.Demosaics, c.demosaic); err != nil {
		return o, err
	}
	if o.Lens, err = parseEnum("lens", opts.Lenses, c.lens); err != nil {
		return o, err
	}
	// "unknown" is a value here, not a failure to parse: it is what SpaceAuto prints, and it
	// resolves per file rather than here. Options.Validate accepts it for the same reason.
	if o.SourceSpace, err = parseEnum("source-space", opts.Spaces, c.sourceSpace); err != nil {
		return o, err
	}

	o.Vignetting = c.vignetting
	o.BaseFix = c.baseFix
	o.Register = !c.noRegister
	o.NoNeutralize = !c.neutralize
	o.Chroma = c.chroma
	o.ChromaTrack = c.chromaTrack
	o.BoostCurve = c.boostCurve
	o.RawLift = c.rawLift
	if c.verbose {
		o.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	c.warnNoOpFlags(o)
	return o, nil
}
