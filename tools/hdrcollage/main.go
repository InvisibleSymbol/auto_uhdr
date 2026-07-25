// Command hdrcollage builds a single Ultra HDR image whose tiles each show the real HDR effect
// at a different threshold, so the settings can be compared on an actual HDR display.
//
// Every tile is rendered from the shipped configuration (arw2uhdr.DefaultOptions) with only
// the tile's own threshold/strength substituted, so the comparison is against what the CLI
// actually produces. -mode defaults to the shipped raw-boost mode.
//
// usage: hdrcollage [flags] <in.ARW> <in.JPG> <out.jpg>
package main

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"strconv"
	"strings"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/hdrbuild"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/raw"
	"github.com/invis/arw2uhdr/internal/register"
	"github.com/invis/arw2uhdr/internal/sonylens"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
	"github.com/invis/arw2uhdr/tools/internal/toolopts"
)

// minimal 5x7 bitmap font (low 5 bits per row) for digits and a few label chars.
var glyphs = map[rune][7]uint8{
	'0': {0x0E, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0E},
	'1': {0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'2': {0x0E, 0x11, 0x01, 0x02, 0x04, 0x08, 0x1F},
	'3': {0x1F, 0x02, 0x04, 0x02, 0x01, 0x11, 0x0E},
	'4': {0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02},
	'5': {0x1F, 0x10, 0x1E, 0x01, 0x01, 0x11, 0x0E},
	'6': {0x06, 0x08, 0x10, 0x1E, 0x11, 0x11, 0x0E},
	'7': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8': {0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E},
	'9': {0x0E, 0x11, 0x11, 0x0F, 0x01, 0x02, 0x0C},
	'.': {0, 0, 0, 0, 0, 0x0C, 0x0C},
	' ': {0, 0, 0, 0, 0, 0, 0},
	't': {0x08, 0x08, 0x1C, 0x08, 0x08, 0x09, 0x06},
	'h': {0x10, 0x10, 0x16, 0x19, 0x11, 0x11, 0x11},
	'r': {0, 0, 0x16, 0x19, 0x10, 0x10, 0x10},
	'=': {0, 0, 0x1F, 0, 0x1F, 0, 0},
	's': {0, 0x0E, 0x10, 0x0E, 0x01, 0x1E, 0},
}

func drawText(im *imaging.Image, s string, x, y, scale int, r, g, b float32) {
	cx := x
	for _, ch := range s {
		gl, ok := glyphs[ch]
		if !ok {
			gl = glyphs[' ']
		}
		for row := 0; row < 7; row++ {
			bits := gl[row]
			for col := 0; col < 5; col++ {
				if bits&(1<<uint(4-col)) != 0 {
					for dy := 0; dy < scale; dy++ {
						for dx := 0; dx < scale; dx++ {
							im.Set(cx+col*scale+dx, y+row*scale+dy, r, g, b)
						}
					}
				}
			}
		}
		cx += 6 * scale
	}
}

func linearize(im *imaging.Image) *imaging.Image {
	out := imaging.New(im.W, im.H)
	for i := range im.Pix {
		out.Pix[i] = color.SRGBDecode(im.Pix[i])
	}
	return out
}

func blit(dst, src *imaging.Image, x0, y0 int) {
	for y := 0; y < src.H; y++ {
		for x := 0; x < src.W; x++ {
			i := (y*src.W + x) * 3
			dst.Set(x0+x, y0+y, src.Pix[i], src.Pix[i+1], src.Pix[i+2])
		}
	}
}

func jpegBytes(im *imaging.Image, q int) ([]byte, error) {
	out := image.NewRGBA(image.Rect(0, 0, im.W, im.H))
	clamp := func(v float32) uint8 {
		if v <= 0 {
			return 0
		}
		if v >= 1 {
			return 255
		}
		return uint8(v*255 + 0.5)
	}
	for p := 0; p < im.W*im.H; p++ {
		out.Pix[p*4] = clamp(im.Pix[p*3])
		out.Pix[p*4+1] = clamp(im.Pix[p*3+1])
		out.Pix[p*4+2] = clamp(im.Pix[p*3+2])
		out.Pix[p*4+3] = 255
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: q}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func main() {
	shipped := arw2uhdr.DefaultOptions()
	cfg, args := parseArgs(os.Args[1:], defaultConfig(shipped))
	if len(args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: hdrcollage [-mode M] [-strength S] [-thresholds a,b,c,d] [-tiles thr:str,...] [-tile W] <in.ARW> <in.JPG> <out.jpg>")
		os.Exit(2)
	}
	arw, jpgPath, outPath := args[0], args[1], args[2]

	mode, err := toolopts.ParseMode(cfg.mode)
	must(err, "mode")
	shipped.Mode = mode

	o := toolopts.Raw(shipped)
	img, _, err := raw.Decode(arw, o)
	must(err, "decode")
	cp, err := sonylens.ReadARW(arw)
	must(err, "params")
	warped := sonylens.Warp(img, cp, sonylens.DefaultWarp())
	jpgIm, err := imaging.LoadImage(jpgPath)
	must(err, "load jpeg")
	sdrLinFull := linearize(jpgIm)
	rawAligned := warped.Resize(jpgIm.W, jpgIm.H)
	aff := register.Estimate(jpgIm, rawAligned, register.Options{})
	rawAligned = aff.Apply(rawAligned, jpgIm.W, jpgIm.H)

	tileH := cfg.tileW * jpgIm.H / jpgIm.W
	sdrT := sdrLinFull.Resize(cfg.tileW, tileH)
	rawT := rawAligned.Resize(cfg.tileW, tileH)
	dispT := jpgIm.Resize(cfg.tileW, tileH)

	tiles := parseTiles(cfg)
	g := grid{cols: 2, tileW: cfg.tileW, tileH: tileH, margin: 34, label: 52}
	GW, GH := g.size(len(tiles))

	baseDisp := imaging.New(GW, GH)
	for i, tl := range tiles {
		x0, y0 := g.origin(i)
		blit(baseDisp, dispT, x0, y0)
		drawText(baseDisp, fmt.Sprintf("thr %.2f  str %.1f", tl.thr, tl.str), x0+8, y0-g.label+8, 5, 1, 0.92, 0.4)
	}
	// sdr grid (linear) exactly matches the base we will JPEG-encode.
	sdrGrid := linearize(baseDisp)
	// hdr grid starts equal to sdr (so margins + labels have gain 0), tiles overwritten.
	hdrGrid := imaging.New(GW, GH)
	copy(hdrGrid.Pix, sdrGrid.Pix)
	for i, tl := range tiles {
		o := shipped
		o.Strength, o.Threshold = tl.str, tl.thr
		hdr, _ := hdrbuild.Build(sdrT, rawT, toolopts.HDRBuild(o))
		x0, y0 := g.origin(i)
		blit(hdrGrid, hdr, x0, y0)
	}

	gmOpt := toolopts.GainMap(shipped)
	gm, meta, err := gainmap.Compute(sdrGrid, hdrGrid, gmOpt)
	must(err, "gainmap")
	base, err := jpegBytes(baseDisp, 92)
	must(err, "jpeg")
	uhdr, err := ultrahdr.Encode(base, gm, meta, toolopts.Encode(shipped))
	must(err, "encode")
	must(os.WriteFile(outPath, uhdr, 0644), "write")
	fmt.Printf("wrote %s  %dx%d  %d tiles  maxBoost=%.2f stops  %d KB\n",
		outPath, GW, GH, len(tiles), meta.MaxLog2[0], len(uhdr)/1024)
}

// config is the collage's own knob set. The defaults come from the shipped
// configuration, so an unflagged tile renders what "arw2uhdr convert" renders.
type config struct {
	mode      string
	strength  float64
	thrSpec   string
	tilesSpec string // explicit tiles as "thr:str,thr:str,..." (overrides -thresholds/-strength)
	tileW     int
}

func defaultConfig(shipped arw2uhdr.Options) config {
	return config{
		mode:     "raw",
		strength: shipped.Strength,
		thrSpec:  "0.65,0.45,0.30,0.15",
		tileW:    1000,
	}
}

// parseArgs pulls the collage flags out of argv (this command predates flag.FlagSet and
// keeps its own parser so positional arguments may appear anywhere). Unrecognized
// arguments, and a flag missing its value, are returned as positionals; a malformed
// number leaves the default in place.
func parseArgs(argv []string, cfg config) (config, []string) {
	args := make([]string, 0, len(argv))
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		hasVal := i+1 < len(argv)
		switch {
		case a == "-mode" && hasVal:
			i++
			cfg.mode = argv[i]
		case a == "-strength" && hasVal:
			i++
			if v, err := strconv.ParseFloat(argv[i], 64); err == nil {
				cfg.strength = v
			}
		case a == "-thresholds" && hasVal:
			i++
			cfg.thrSpec = argv[i]
		case a == "-tiles" && hasVal:
			i++
			cfg.tilesSpec = argv[i]
		case a == "-tile" && hasVal:
			i++
			if v, err := strconv.Atoi(argv[i]); err == nil && v > 0 {
				cfg.tileW = v
			}
		default:
			args = append(args, a)
		}
	}
	return cfg, args
}

// tile is one cell of the collage: the dials it renders with.
type tile struct{ thr, str float64 }

// parseTiles expands the tile spec. -tiles wins over -thresholds; a tile without its own
// ":strength" inherits cfg.strength.
func parseTiles(cfg config) []tile {
	spec, withStrength := cfg.thrSpec, false
	if cfg.tilesSpec != "" {
		spec, withStrength = cfg.tilesSpec, true
	}
	toks := strings.Split(spec, ",")
	tiles := make([]tile, 0, len(toks))
	for _, tok := range toks {
		parts := strings.SplitN(strings.TrimSpace(tok), ":", 2)
		t, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		if err != nil {
			continue // a junk token must not become a threshold-0 tile
		}
		s := cfg.strength
		if withStrength && len(parts) == 2 {
			if v, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64); err == nil {
				s = v
			}
		}
		tiles = append(tiles, tile{t, s})
	}
	return tiles
}

// grid is the collage layout: cols columns of tileW×tileH tiles, each with a label strip
// of height label above it, margin px around and between. Tiles fill row-major.
type grid struct{ cols, tileW, tileH, margin, label int }

func (g grid) rows(n int) int {
	if n <= 0 {
		return 0
	}
	return (n + g.cols - 1) / g.cols
}

// size returns the canvas dimensions holding n tiles.
func (g grid) size(n int) (w, h int) {
	return g.cols*g.tileW + (g.cols+1)*g.margin,
		g.rows(n)*(g.tileH+g.label) + (g.rows(n)+1)*g.margin
}

// origin returns the top-left corner of tile i (the image, below its label strip).
func (g grid) origin(i int) (x, y int) {
	r, c := i/g.cols, i%g.cols
	return g.margin + c*(g.tileW+g.margin),
		g.margin + r*(g.tileH+g.label+g.margin) + g.label
}

func must(err error, ctx string) {
	if err != nil {
		fmt.Fprintln(os.Stderr, ctx+":", err)
		os.Exit(1)
	}
}
