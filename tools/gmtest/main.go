// Command gmtest runs the HDR half of the pipeline on a real ARW+JPEG pair and writes
// visualization images plus real Ultra HDR files. Supports an HDR-strength sweep.
//
// Everything starts from the shipped configuration (arw2uhdr.DefaultOptions), including
// the HDR mode: -mode defaults to the raw-boost mode the CLI ships, and the numeric flags
// default to the shipped dials, so an unflagged run reproduces "arw2uhdr convert".
//
// usage: gmtest [flags] <in.ARW> <in.JPG> <outPrefix>
package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/hdrbuild"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/opts"
	"github.com/invis/arw2uhdr/internal/raw"
	"github.com/invis/arw2uhdr/internal/register"
	"github.com/invis/arw2uhdr/internal/sonylens"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

func main() {
	shipped := arw2uhdr.DefaultOptions()
	mode := flag.String("mode", opts.Modes.Name(shipped.Mode), "HDR mode: "+opts.Modes.List())
	strength := flag.Float64("strength", shipped.Strength, "HDR boost strength (raw mode: multiplier on the measured RAW gain)")
	threshold := flag.Float64("threshold", shipped.Threshold, "HDR boost threshold (lower reaches more of the image)")
	maxboost := flag.Float64("maxboost", shipped.MaxBoost, "hard ceiling on boost (stops)")
	gmscale := flag.Int("gmscale", shipped.GainMapScale, "gain map downsample factor (1 = full res)")
	gmquality := flag.Int("gmquality", shipped.GainMapQuality, "gain map JPEG quality")
	blurfrac := flag.Float64("blur", -1, "boost blur frac (-1 = default; 0 = pointwise)")
	reclo := flag.Float64("reclo", -1, "recovery gate low (-1 = default)")
	sweep := flag.String("sweep", "", "strength sweep e.g. '0,1,2,3' -> gain maps")
	tsweep := flag.String("tsweep", "", "threshold sweep e.g. '0.2,0.35,0.5,0.65' at fixed -strength")
	flag.Parse()
	if flag.NArg() < 3 {
		fmt.Fprintln(os.Stderr, "usage: gmtest [flags] <in.ARW> <in.JPG> <outPrefix>")
		os.Exit(2)
	}
	arw, jpgPath, prefix := flag.Arg(0), flag.Arg(1), flag.Arg(2)

	hdrMode, err := opts.Modes.Parse(*mode)
	must(err, "mode")
	shipped.Mode = hdrMode
	shipped.MaxBoost, shipped.GainMapQuality = *maxboost, *gmquality
	// -gmscale is applied per encode below; the visualization maps stay full-res.

	// --- pipeline up to the aligned linear RAW (done once) ---
	ro := opts.Raw(shipped)
	img, meta, err := raw.Decode(arw, ro)
	must(err, "decode")
	cp, err := sonylens.ReadARW(arw)
	must(err, "params")
	warped := sonylens.Warp(img, cp, opts.Warp(shipped))
	jpg, err := imaging.LoadImage(jpgPath)
	must(err, "load jpeg")
	sdrLin := linearize(jpg)
	rawAligned := warped.Resize(jpg.W, jpg.H)
	aff := register.Estimate(jpg, rawAligned, register.Options{})
	rawAligned = aff.Apply(rawAligned, jpg.W, jpg.H)
	fmt.Printf("decoded %dx%d (%s); registration Sx=%.4f Sy=%.4f\n",
		meta.Width, meta.Height, meta.Model, aff.Sx, aff.Sy)

	buildOpts := func(s float64) hdrbuild.Options {
		o := shipped
		o.Strength, o.Threshold = s, *threshold
		b := opts.HDRBuild(o)
		if *blurfrac >= 0 {
			b.BlurFrac = *blurfrac
		}
		if *reclo >= 0 {
			b.RecoverLo = *reclo
		}
		return b
	}

	if *sweep != "" {
		vals, err := parseFloats(*sweep)
		must(err, "sweep")
		for _, s := range vals {
			hdr, _ := hdrbuild.Build(sdrLin, rawAligned, buildOpts(s))
			gm, m, err := gainmap.Compute(sdrLin, hdr, gmOpts(shipped, false))
			must(err, "gm")
			save(gm.ToImage(), fmt.Sprintf("%s_gm_s%.1f.png", prefix, s))
			fmt.Printf("strength=%.1f  coverage=%.1f%%  maxBoost=%.2f stops\n", s, coverage(gm, m), m.MaxLog2[0])
		}
		return
	}
	if *tsweep != "" {
		vals, err := parseFloats(*tsweep)
		must(err, "tsweep")
		for _, t := range vals {
			b := buildOpts(*strength)
			b.Threshold = t
			hdr, _ := hdrbuild.Build(sdrLin, rawAligned, b)
			gm, m, err := gainmap.Compute(sdrLin, hdr, gmOpts(shipped, false))
			must(err, "gm")
			save(gm.ToImage(), fmt.Sprintf("%s_gm_t%.2f.png", prefix, t))
			fmt.Printf("threshold=%.2f (strength=%.1f)  coverage=%.1f%%  maxBoost=%.2f stops\n",
				t, *strength, coverage(gm, m), m.MaxLog2[0])
		}
		return
	}

	// --- single setting: viz + real Ultra HDR files ---
	hdr, k := hdrbuild.Build(sdrLin, rawAligned, buildOpts(*strength))
	fmt.Printf("anchor k=[%.2f %.2f %.2f]  strength=%.1f threshold=%.2f\n", k[0], k[1], k[2], *strength, *threshold)

	gmS, metaS, err := gainmap.Compute(sdrLin, hdr, gmOpts(shipped, false))
	must(err, "gm single")
	gmR, _, err := gainmap.Compute(sdrLin, hdr, gmOpts(shipped, true))
	must(err, "gm rgb")
	fmt.Printf("coverage(gain>0.1 stop) = %.1f%%  maxBoost=%.2f stops\n", coverage(gmS, metaS), metaS.MaxLog2[0])
	save(jpg, prefix+"_sdr.png")
	save(gmS.ToImage(), prefix+"_gm_single.png")
	save(gmR.ToImage(), prefix+"_gm_rgb.png")
	// reconstruct the HDR and expose down to reveal whether highlight detail survives.
	rec := gainmap.Reconstruct(sdrLin, gmS, metaS, 1.0)
	for i := range rec.Pix {
		rec.Pix[i] = color.SRGBEncode(rec.Pix[i] * 0.35)
	}
	save(rec, prefix+"_hdrdown.png")

	baseBytes, err := os.ReadFile(jpgPath)
	must(err, "read base jpeg")
	// Both gain-map kinds, each named after the --gainmap value that would reproduce it, so
	// the suffix on the file is a word the CLI actually accepts.
	writeUHDR := func(m arw2uhdr.GainMapMode) {
		suffix := opts.GainMaps.Name(m)
		go4 := gmOpts(shipped, m == arw2uhdr.GainMapRGB)
		go4.ScaleFactor = *gmscale
		g4, m4, err := gainmap.Compute(sdrLin, hdr, go4)
		must(err, "gm encode")
		out, err := ultrahdr.Encode(baseBytes, g4, m4, opts.Encode(shipped))
		must(err, "encode")
		must(os.WriteFile(prefix+"_ultrahdr_"+suffix+".jpg", out, 0644), "write")
		fmt.Printf("wrote %s_ultrahdr_%s.jpg (%d KB, gmscale=%d q=%d)\n", prefix, suffix, len(out)/1024, *gmscale, *gmquality)
	}
	writeUHDR(arw2uhdr.GainMapLuminance)
	writeUHDR(arw2uhdr.GainMapRGB)
}

// parseFloats reads a comma-separated sweep spec. A token that is not a number is
// an error: silently sweeping it as 0 would render a strength-0 (or threshold-0)
// frame that looks like a legitimate result.
func parseFloats(spec string) ([]float64, error) {
	toks := splitCommas(spec)
	out := make([]float64, 0, len(toks))
	for _, tok := range toks {
		v, err := strconv.ParseFloat(strings.TrimSpace(tok), 64)
		if err != nil {
			return nil, fmt.Errorf("%q in %q is not a number", tok, spec)
		}
		out = append(out, v)
	}
	return out, nil
}

// coverage: percent of gain-map pixels encoding more than ~0.1 stop of boost.
func coverage(gm *gainmap.GainMap, m gainmap.Metadata) float64 {
	if m.MaxLog2[0] <= 0 {
		return 0
	}
	thr := 0.1 / m.MaxLog2[0] * 255 // encoded value for 0.1 stop
	var n, tot int
	stepC := gm.Channels
	for p := 0; p < gm.W*gm.H; p++ {
		if float64(gm.Pix[p*stepC]) > thr {
			n++
		}
		tot++
	}
	return 100 * float64(n) / float64(tot)
}

// gmOpts is the shipped gain-map configuration with only the single/RGB choice
// overridden, so the two written maps differ in channel count and nothing else.
func gmOpts(o arw2uhdr.Options, multi bool) gainmap.Options {
	g := opts.GainMap(o)
	g.MultiChannel = multi
	return g
}

func splitCommas(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ',' {
			out = append(out, cur)
			cur = ""
		} else {
			cur += string(r)
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func linearize(im *imaging.Image) *imaging.Image {
	out := imaging.New(im.W, im.H)
	for i := range im.Pix {
		out.Pix[i] = color.SRGBDecode(im.Pix[i])
	}
	return out
}

func save(im *imaging.Image, path string) {
	must(im.SavePNG8(path), "save "+path)
}

func must(err error, ctx string) {
	if err != nil {
		fmt.Fprintln(os.Stderr, ctx+":", err)
		os.Exit(1)
	}
}
