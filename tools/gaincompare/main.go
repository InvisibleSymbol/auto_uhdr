// Command gaincompare sweeps the chroma dial and renders the resulting RGB gain
// map three times side by side, so the colour of the recovered highlights can be
// compared on one pair. Left is --chroma 0.3, the shipped default; middle is a
// flat --chroma 1.0; right is --chroma 1.0 with chroma tracking on.
//
// Everything else is the shipped configuration (arw2uhdr.DefaultOptions), except
// that the map is always computed full-resolution and per-channel so the three
// panels show the true per-channel detail, and highlight neutralization is off in
// all three so it cannot mask the dial being compared.
//
// usage: gaincompare <in.ARW> <in.JPG> <out.png>
package main

import (
	"fmt"
	"os"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/hdrbuild"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/raw"
	"github.com/invis/arw2uhdr/internal/register"
	"github.com/invis/arw2uhdr/internal/sonylens"
	"github.com/invis/arw2uhdr/tools/internal/toolopts"
)

func main() {
	if len(os.Args) < 4 {
		fmt.Fprintln(os.Stderr, "usage: gaincompare <in.ARW> <in.JPG> <out.png>")
		os.Exit(2)
	}
	arw, jpgPath, out := os.Args[1], os.Args[2], os.Args[3]
	shipped := arw2uhdr.DefaultOptions()

	ro := toolopts.Raw(shipped)
	img, _, err := raw.Decode(arw, ro)
	must(err)
	cp, err := sonylens.ReadARW(arw)
	must(err)
	warped := sonylens.Warp(img, cp, sonylens.DefaultWarp())
	jpg, err := imaging.LoadImage(jpgPath)
	must(err)
	sdrLin := imaging.New(jpg.W, jpg.H)
	for i := range sdrLin.Pix {
		sdrLin.Pix[i] = color.SRGBDecode(jpg.Pix[i])
	}
	rawA := warped.Resize(jpg.W, jpg.H)
	aff := register.Estimate(jpg, rawA, register.Options{})
	rawA = aff.Apply(rawA, jpg.W, jpg.H)

	// The shipped render, with only the chroma dial swept below.
	base := toolopts.HDRBuild(shipped)

	// Full-res + per-channel so the panels show the real per-channel gain, and no
	// highlight neutralization so it cannot hide the dial under comparison.
	gmOpt := toolopts.GainMap(shipped)
	gmOpt.MultiChannel = true
	gmOpt.ScaleFactor = 1
	gmOpt.NeutralizeHighlights = false

	mk := func(chroma float64, track bool) *imaging.Image {
		o := base
		o.ChromaStrength = chroma
		o.ChromaTrack = track
		hdr, _ := hdrbuild.Build(sdrLin, rawA, o)
		gm, _, _ := gainmap.Compute(sdrLin, hdr, gmOpt)
		return enc(orient(gm.ToImage(), cp.Orientation))
	}
	panel := hstack3(mk(0.3, false), mk(1.0, false), mk(1.0, true))
	if panel.W > 1800 {
		s := 1800.0 / float64(panel.W)
		panel = panel.Resize(int(float64(panel.W)*s), int(float64(panel.H)*s))
	}
	must(panel.SavePNG8(out))
	fmt.Println("wrote", out, "(RGB gain map, chroma sweep  left: 0.3 flat (shipped)   middle: 1.0 flat   right: 1.0 tracked)")
}

func enc(im *imaging.Image) *imaging.Image {
	for i := range im.Pix {
		im.Pix[i] = color.SRGBEncode(im.Pix[i])
	}
	return im
}

func hstack3(a, b, c *imaging.Image) *imaging.Image {
	H := a.H
	gap := 6
	dst := imaging.New(a.W+b.W+c.W+2*gap, H)
	blit := func(src *imaging.Image, x0 int) {
		for y := 0; y < src.H && y < H; y++ {
			for x := 0; x < src.W; x++ {
				si := (y*src.W + x) * 3
				di := (y*dst.W + x0 + x) * 3
				dst.Pix[di], dst.Pix[di+1], dst.Pix[di+2] = src.Pix[si], src.Pix[si+1], src.Pix[si+2]
			}
		}
	}
	blit(a, 0)
	blit(b, a.W+gap)
	blit(c, a.W+b.W+2*gap)
	return dst
}

func orient(im *imaging.Image, o int) *imaging.Image {
	switch o {
	case 6:
		dst := imaging.New(im.H, im.W)
		for y := 0; y < im.H; y++ {
			for x := 0; x < im.W; x++ {
				r, g, b := im.At(x, y)
				dst.Set(im.H-1-y, x, r, g, b)
			}
		}
		return dst
	case 8:
		dst := imaging.New(im.H, im.W)
		for y := 0; y < im.H; y++ {
			for x := 0; x < im.W; x++ {
				r, g, b := im.At(x, y)
				dst.Set(y, im.W-1-x, r, g, b)
			}
		}
		return dst
	}
	return im
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
