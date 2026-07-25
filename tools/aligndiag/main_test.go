package main

import (
	"math"
	"testing"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/imaging"
)

func TestParseCrop(t *testing.T) {
	const w, h = 640, 480
	cases := []struct {
		name    string
		spec    string
		want    [4]int
		wantErr bool
	}{
		{name: "empty means the whole frame", spec: "", want: [4]int{0, 0, w, h}},
		{name: "blank means the whole frame", spec: "   ", want: [4]int{0, 0, w, h}},
		{name: "a rectangle", spec: "10,20,100,200", want: [4]int{10, 20, 100, 200}},
		{name: "spaces around the numbers", spec: " 10 , 20 , 100 , 200 ", want: [4]int{10, 20, 100, 200}},
		{name: "the full frame explicitly", spec: "0,0,640,480", want: [4]int{0, 0, w, h}},
		{name: "one pixel", spec: "5,5,6,6", want: [4]int{5, 5, 6, 6}},

		{name: "too few values", spec: "10,20", wantErr: true},
		{name: "too many values", spec: "1,2,3,4,5", wantErr: true},
		{name: "not a number", spec: "abc", wantErr: true},
		{name: "one bad value", spec: "10,20,x,200", wantErr: true},
		{name: "past the right edge", spec: "0,0,641,480", wantErr: true},
		{name: "past the bottom edge", spec: "0,0,640,481", wantErr: true},
		{name: "wildly oversized (used to exhaust memory)", spec: "0,0,99999,99999", wantErr: true},
		{name: "negative origin", spec: "-1,0,100,100", wantErr: true},
		{name: "inverted x", spec: "100,0,10,100", wantErr: true},
		{name: "inverted y", spec: "0,100,100,10", wantErr: true},
		{name: "zero width", spec: "10,10,10,100", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x0, y0, x1, y1, err := parseCrop(tc.spec, w, h)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseCrop(%q) = %d,%d,%d,%d; want an error", tc.spec, x0, y0, x1, y1)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseCrop(%q): %v", tc.spec, err)
			}
			if got := [4]int{x0, y0, x1, y1}; got != tc.want {
				t.Errorf("parseCrop(%q) = %v, want %v", tc.spec, got, tc.want)
			}
			// A valid crop must be safe to index.
			if x1 > w || y1 > h || x0 < 0 || y0 < 0 || x1 <= x0 || y1 <= y0 {
				t.Errorf("parseCrop(%q) accepted an unsafe rectangle %d,%d,%d,%d", tc.spec, x0, y0, x1, y1)
			}
		})
	}
}

// anchor is the exposure match between the JPEG and the RAW; a wrong k makes the
// right-hand panel brighter or darker than the left for reasons that are not the
// image, which is exactly the thing this command is used to judge.
func TestAnchorRecoversAKnownGain(t *testing.T) {
	const w, h = 40, 40
	sdr, raw := imaging.New(w, h), imaging.New(w, h)
	want := [3]float64{2, 3, 4}
	for p := 0; p < w*h; p++ {
		// Midtones only (the sampler ignores anything outside 0.1..0.8).
		v := 0.15 + 0.6*float64(p%97)/97
		for c := 0; c < 3; c++ {
			sdr.Pix[p*3+c] = float32(v)
			raw.Pix[p*3+c] = float32(v / want[c])
		}
	}
	got := anchor(sdr, raw)
	for c := 0; c < 3; c++ {
		if math.Abs(got[c]-want[c]) > 0.02*want[c] {
			t.Errorf("channel %d: k = %.4f, want %.4f", c, got[c], want[c])
		}
	}
}

func TestAnchorFallsBackToUnityWithNoUsableMidtones(t *testing.T) {
	// An all-black frame: no pixel passes the sampler's gates.
	sdr, raw := imaging.New(8, 8), imaging.New(8, 8)
	got := anchor(sdr, raw)
	for c := 0; c < 3; c++ {
		if got[c] != 1 {
			t.Errorf("channel %d: k = %v, want the unity fallback 1", c, got[c])
		}
	}
}

func TestPutTMAppliesTheExposureThenEncodes(t *testing.T) {
	dst := imaging.New(2, 1)
	putTM(dst, 0, 0, 0.5, 0.5, 0.5, 0.35)
	r, _, _ := dst.At(0, 0)
	if want := color.SRGBEncode(0.5 * 0.35); r != want {
		t.Errorf("putTM = %v, want SRGBEncode(0.5*0.35) = %v", r, want)
	}
	// exp 1 must be a plain encode, and 0 must be black.
	putTM(dst, 1, 0, 1, 1, 1, 1)
	if r, _, _ := dst.At(1, 0); r < 0.999 {
		t.Errorf("putTM(1, exp=1) = %v, want 1", r)
	}
}
