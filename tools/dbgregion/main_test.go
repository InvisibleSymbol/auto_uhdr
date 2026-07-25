package main

import (
	"math"
	"testing"

	"github.com/invis/arw2uhdr/internal/imaging"
)

func TestParseRegion(t *testing.T) {
	cases := []struct {
		name         string
		cx, cy, w, h string
		want         region
		wantErr      bool
	}{
		{name: "plain", cx: "10", cy: "20", w: "30", h: "40", want: region{10, 20, 30, 40}},
		{name: "spaces", cx: " 10", cy: "20 ", w: " 30 ", h: "40", want: region{10, 20, 30, 40}},
		{name: "origin at zero", cx: "0", cy: "0", w: "1", h: "1", want: region{0, 0, 1, 1}},

		{name: "junk cx", cx: "x", cy: "20", w: "30", h: "40", wantErr: true},
		{name: "junk cy", cx: "10", cy: "", w: "30", h: "40", wantErr: true},
		{name: "junk width", cx: "10", cy: "20", w: "wide", h: "40", wantErr: true},
		{name: "float width", cx: "10", cy: "20", w: "30.5", h: "40", wantErr: true},
		{name: "zero width", cx: "10", cy: "20", w: "0", h: "40", wantErr: true},
		{name: "negative height", cx: "10", cy: "20", w: "30", h: "-4", wantErr: true},
		{name: "negative origin", cx: "-1", cy: "20", w: "30", h: "40", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseRegion(tc.cx, tc.cy, tc.w, tc.h)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseRegion(%q,%q,%q,%q) = %+v; want an error", tc.cx, tc.cy, tc.w, tc.h, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseRegion(%q,%q,%q,%q): %v", tc.cx, tc.cy, tc.w, tc.h, err)
			}
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestRegionCheck(t *testing.T) {
	const w, h = 100, 50
	cases := []struct {
		r    region
		want bool // true = fits
	}{
		{region{0, 0, 100, 50}, true},
		{region{99, 49, 1, 1}, true},
		{region{0, 0, 101, 50}, false},
		{region{0, 0, 100, 51}, false},
		{region{100, 0, 1, 1}, false},
		{region{50, 25, 60, 10}, false},
	}
	for _, tc := range cases {
		err := tc.r.check(w, h)
		if (err == nil) != tc.want {
			t.Errorf("region %+v in %dx%d: err=%v, want fits=%v", tc.r, w, h, err, tc.want)
		}
	}
}

func TestHighlightMode(t *testing.T) {
	if got := highlightMode(); got != 2 {
		t.Errorf("unset DBG_HIGHLIGHT gave %d, want the libraw blend default 2", got)
	}
	for _, tc := range []struct {
		env  string
		want int
	}{
		{"0", 0}, {"1", 1}, {"2", 2}, {"9", 9},
		{"", 2},      // empty is treated as unset
		{"blend", 2}, // unparseable falls back to the default rather than 0
		{" 1", 2},    // strconv.Atoi does not trim, so this is unparseable too
		{"-1", -1},   // passed through to libraw, which will reject it
	} {
		t.Setenv("DBG_HIGHLIGHT", tc.env)
		if got := highlightMode(); got != tc.want {
			t.Errorf("DBG_HIGHLIGHT=%q gave %d, want %d", tc.env, got, tc.want)
		}
	}
}

// The anchor is printed and used to scale the RAW crops; if it were wrong the
// colour cast this command exists to diagnose would be the command's own.
func TestAnchorRecoversAKnownGain(t *testing.T) {
	const w, h = 60, 60
	sdr, raw := imaging.New(w, h), imaging.New(w, h)
	want := [3]float64{1.5, 2, 2.5}
	for p := 0; p < w*h; p++ {
		v := 0.2 + 0.6*float64(p%89)/89 // luma inside the 0.12..0.90 gate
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

// A frame with no midtones at all used to index an empty slice and panic.
func TestAnchorSurvivesAFrameWithNoMidtones(t *testing.T) {
	for _, name := range []string{"all black", "all clipped"} {
		sdr, raw := imaging.New(8, 8), imaging.New(8, 8)
		if name == "all clipped" {
			for i := range sdr.Pix {
				sdr.Pix[i], raw.Pix[i] = 1, 1
			}
		}
		got := anchor(sdr, raw)
		for c := 0; c < 3; c++ {
			if got[c] != 1 {
				t.Errorf("%s: channel %d k = %v, want the unity fallback 1", name, c, got[c])
			}
		}
	}
}
