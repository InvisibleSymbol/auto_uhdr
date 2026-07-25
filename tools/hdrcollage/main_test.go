package main

import (
	"bytes"
	"image/jpeg"
	"reflect"
	"testing"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/tools/internal/toolopts"
)

func shippedCfg() config { return defaultConfig(arw2uhdr.DefaultOptions()) }

// --- flag parsing -----------------------------------------------------------

// The collage exists to show what the shipped dials do, so an unflagged run must
// start from them and not from a hard-coded number that drifts.
func TestDefaultConfigTracksTheShippedOptions(t *testing.T) {
	shipped := arw2uhdr.DefaultOptions()
	cfg := defaultConfig(shipped)
	if cfg.strength != shipped.Strength {
		t.Errorf("default strength %v, want the shipped %v", cfg.strength, shipped.Strength)
	}
	if cfg.mode != "raw" {
		t.Errorf("default mode %q, want %q (the shipped mode)", cfg.mode, "raw")
	}
	if _, err := toolopts.ParseMode(cfg.mode); err != nil {
		t.Errorf("the default mode does not parse: %v", err)
	}
	if cfg.tileW <= 0 {
		t.Errorf("default tile width %d", cfg.tileW)
	}
	if got := parseTiles(cfg); len(got) == 0 {
		t.Error("the default threshold spec yields no tiles")
	}
}

func TestParseArgs(t *testing.T) {
	base := shippedCfg()
	cases := []struct {
		name     string
		argv     []string
		want     config
		wantArgs []string
	}{
		{
			name:     "positionals only",
			argv:     []string{"a.ARW", "a.JPG", "out.jpg"},
			want:     base,
			wantArgs: []string{"a.ARW", "a.JPG", "out.jpg"},
		},
		{
			name:     "flags before positionals",
			argv:     []string{"-mode", "highlight", "-strength", "2.5", "-tile", "640", "a.ARW", "a.JPG", "out.jpg"},
			want:     config{mode: "highlight", strength: 2.5, thrSpec: base.thrSpec, tileW: 640},
			wantArgs: []string{"a.ARW", "a.JPG", "out.jpg"},
		},
		{
			name:     "flags interleaved with positionals",
			argv:     []string{"a.ARW", "-strength", "3", "a.JPG", "-thresholds", "0.1,0.2", "out.jpg"},
			want:     config{mode: base.mode, strength: 3, thrSpec: "0.1,0.2", tileW: base.tileW},
			wantArgs: []string{"a.ARW", "a.JPG", "out.jpg"},
		},
		{
			name:     "tiles spec",
			argv:     []string{"-tiles", "0.5:1,0.3:2"},
			want:     config{mode: base.mode, strength: base.strength, thrSpec: base.thrSpec, tilesSpec: "0.5:1,0.3:2", tileW: base.tileW},
			wantArgs: []string{},
		},
		{
			name:     "malformed numbers keep the default",
			argv:     []string{"-strength", "abc", "-tile", "notanint"},
			want:     base,
			wantArgs: []string{},
		},
		{
			name:     "a non-positive tile width is rejected",
			argv:     []string{"-tile", "0"},
			want:     base,
			wantArgs: []string{},
		},
		{
			name:     "a trailing flag with no value is a positional",
			argv:     []string{"a.ARW", "-strength"},
			want:     base,
			wantArgs: []string{"a.ARW", "-strength"},
		},
		{
			name:     "unknown flags are passed through, not swallowed",
			argv:     []string{"-nope", "a.ARW"},
			want:     base,
			wantArgs: []string{"-nope", "a.ARW"},
		},
		{
			name:     "the last occurrence wins",
			argv:     []string{"-strength", "1", "-strength", "9"},
			want:     config{mode: base.mode, strength: 9, thrSpec: base.thrSpec, tileW: base.tileW},
			wantArgs: []string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, args := parseArgs(tc.argv, shippedCfg())
			if got != tc.want {
				t.Errorf("config = %+v, want %+v", got, tc.want)
			}
			if !reflect.DeepEqual(args, tc.wantArgs) {
				t.Errorf("positionals = %q, want %q", args, tc.wantArgs)
			}
		})
	}
}

// --- tile spec --------------------------------------------------------------

func TestParseTiles(t *testing.T) {
	cases := []struct {
		name string
		cfg  config
		want []tile
	}{
		{
			name: "thresholds inherit the shared strength",
			cfg:  config{thrSpec: "0.65,0.45", strength: 1.5},
			want: []tile{{0.65, 1.5}, {0.45, 1.5}},
		},
		{
			name: "-tiles overrides -thresholds",
			cfg:  config{thrSpec: "0.9", tilesSpec: "0.5:2,0.3:4", strength: 1},
			want: []tile{{0.5, 2}, {0.3, 4}},
		},
		{
			name: "a tile without its own strength inherits",
			cfg:  config{tilesSpec: "0.5,0.3:4", strength: 1.25},
			want: []tile{{0.5, 1.25}, {0.3, 4}},
		},
		{
			name: "whitespace is tolerated",
			cfg:  config{tilesSpec: " 0.5 : 2 , 0.3 ", strength: 1},
			want: []tile{{0.5, 2}, {0.3, 1}},
		},
		{
			name: "a junk threshold is skipped, not rendered as threshold 0",
			cfg:  config{thrSpec: "0.65,junk,0.30", strength: 1},
			want: []tile{{0.65, 1}, {0.30, 1}},
		},
		{
			name: "a junk strength falls back to the shared one",
			cfg:  config{tilesSpec: "0.5:x", strength: 1.5},
			want: []tile{{0.5, 1.5}},
		},
		{
			name: "an empty spec renders nothing",
			cfg:  config{thrSpec: "", strength: 1},
			want: []tile{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseTiles(tc.cfg)
			if len(got) != len(tc.want) {
				t.Fatalf("got %d tiles %v, want %d %v", len(got), got, len(tc.want), tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("tile %d = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

// --- layout -----------------------------------------------------------------

func TestGridRows(t *testing.T) {
	g := grid{cols: 2}
	for _, tc := range []struct{ n, want int }{{0, 0}, {-1, 0}, {1, 1}, {2, 1}, {3, 2}, {4, 2}, {5, 3}} {
		if got := g.rows(tc.n); got != tc.want {
			t.Errorf("rows(%d) = %d, want %d", tc.n, got, tc.want)
		}
	}
	g3 := grid{cols: 3}
	for _, tc := range []struct{ n, want int }{{1, 1}, {3, 1}, {4, 2}, {7, 3}} {
		if got := g3.rows(tc.n); got != tc.want {
			t.Errorf("cols=3 rows(%d) = %d, want %d", tc.n, got, tc.want)
		}
	}
}

// Every tile, plus its label strip, has to land inside the canvas the same call
// to size() reserved; otherwise a tile is silently clipped off the collage.
func TestGridTilesFitInsideTheCanvas(t *testing.T) {
	for _, g := range []grid{
		{cols: 2, tileW: 1000, tileH: 667, margin: 34, label: 52},
		{cols: 2, tileW: 100, tileH: 100, margin: 0, label: 0},
		{cols: 3, tileW: 640, tileH: 480, margin: 10, label: 20},
		{cols: 1, tileW: 200, tileH: 300, margin: 5, label: 7},
	} {
		for n := 1; n <= 9; n++ {
			w, h := g.size(n)
			for i := range n {
				x, y := g.origin(i)
				if x < 0 || y-g.label < 0 {
					t.Errorf("%+v n=%d tile %d starts at %d,%d (label strip above y=0)", g, n, i, x, y)
				}
				if x+g.tileW > w || y+g.tileH > h {
					t.Errorf("%+v n=%d tile %d spans to %d,%d, past the %dx%d canvas",
						g, n, i, x+g.tileW, y+g.tileH, w, h)
				}
			}
		}
	}
}

func TestGridTilesDoNotOverlap(t *testing.T) {
	g := grid{cols: 2, tileW: 100, tileH: 60, margin: 8, label: 12}
	const n = 7
	type box struct{ x0, y0, x1, y1 int }
	boxes := make([]box, 0, n)
	for i := range n {
		x, y := g.origin(i)
		// The label strip belongs to the tile, so claim it too.
		boxes = append(boxes, box{x, y - g.label, x + g.tileW, y + g.tileH})
	}
	for i := range boxes {
		for j := i + 1; j < len(boxes); j++ {
			a, b := boxes[i], boxes[j]
			if a.x0 < b.x1 && b.x0 < a.x1 && a.y0 < b.y1 && b.y0 < a.y1 {
				t.Errorf("tiles %d %+v and %d %+v overlap", i, a, j, b)
			}
		}
	}
}

func TestGridFillsRowMajor(t *testing.T) {
	g := grid{cols: 2, tileW: 100, tileH: 60, margin: 8, label: 12}
	x0, y0 := g.origin(0)
	x1, y1 := g.origin(1)
	x2, y2 := g.origin(2)
	if y1 != y0 || x1 <= x0 {
		t.Errorf("tile 1 at %d,%d should sit to the right of tile 0 at %d,%d", x1, y1, x0, y0)
	}
	if x2 != x0 || y2 <= y0 {
		t.Errorf("tile 2 at %d,%d should start the next row under tile 0 at %d,%d", x2, y2, x0, y0)
	}
}

func TestGridSizeIsZeroTilesSafe(t *testing.T) {
	g := grid{cols: 2, tileW: 100, tileH: 60, margin: 8, label: 12}
	w, h := g.size(0)
	if w <= 0 || h < 0 {
		t.Errorf("size(0) = %dx%d", w, h)
	}
}

// --- pixels -----------------------------------------------------------------

func TestBlitPlacesPixelsAtTheOffset(t *testing.T) {
	dst := imaging.New(20, 20)
	src := imaging.New(3, 2)
	for y := 0; y < src.H; y++ {
		for x := 0; x < src.W; x++ {
			src.Set(x, y, float32(x), float32(y), 1)
		}
	}
	blit(dst, src, 5, 7)
	for y := 0; y < src.H; y++ {
		for x := 0; x < src.W; x++ {
			sr, sg, _ := src.At(x, y)
			dr, dg, _ := dst.At(5+x, 7+y)
			if dr != sr || dg != sg {
				t.Errorf("src(%d,%d)=(%v,%v) landed as (%v,%v)", x, y, sr, sg, dr, dg)
			}
		}
	}
	if r, _, _ := dst.At(4, 7); r != 0 {
		t.Error("blit wrote left of the offset")
	}
	if r, _, _ := dst.At(8, 7); r != 0 {
		t.Error("blit wrote right of the source width")
	}
}

func TestJpegBytesRoundTripsAndClamps(t *testing.T) {
	im := imaging.New(16, 8)
	for p := 0; p < im.W*im.H; p++ {
		im.Pix[p*3] = -2 // must clamp to 0, not wrap to white
		im.Pix[p*3+1] = 0.5
		im.Pix[p*3+2] = 9 // must clamp to 255
	}
	b, err := jpegBytes(im, 90)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("jpegBytes did not produce a decodable JPEG: %v", err)
	}
	if w := dec.Bounds().Dx(); w != im.W || dec.Bounds().Dy() != im.H {
		t.Errorf("decoded %dx%d, want %dx%d", w, dec.Bounds().Dy(), im.W, im.H)
	}
	r, g, bl, _ := dec.At(8, 4).RGBA()
	if r>>8 > 4 {
		t.Errorf("-2.0 encoded as %d, want ~0", r>>8)
	}
	if bl>>8 < 250 {
		t.Errorf("9.0 encoded as %d, want ~255", bl>>8)
	}
	if mid := g >> 8; mid < 118 || mid > 138 {
		t.Errorf("0.5 encoded as %d, want ~128", mid)
	}
}

func TestLinearizeIsMonotonicAndDarkensMidtones(t *testing.T) {
	im := imaging.New(3, 1)
	im.Set(0, 0, 0, 0.5, 1)
	got := linearize(im)
	r, g, b := got.At(0, 0)
	if r != 0 {
		t.Errorf("linearize(0) = %v, want 0", r)
	}
	if b < 0.999 || b > 1.001 {
		t.Errorf("linearize(1) = %v, want 1", b)
	}
	if g >= 0.5 || g <= 0 {
		t.Errorf("linearize(0.5) = %v, want a value in (0, 0.5) — sRGB decode darkens midtones", g)
	}
}
