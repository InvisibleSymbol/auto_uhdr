package main

import (
	"math"
	"reflect"
	"testing"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/tools/internal/toolopts"
)

func TestSplitCommas(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"1", []string{"1"}},
		{"1,2,3", []string{"1", "2", "3"}},
		{"1,2,", []string{"1", "2"}}, // a trailing comma is not an extra frame
		{",1", []string{"", "1"}},    // but an interior empty is kept, so it can be rejected
		{"0.5, 1.5", []string{"0.5", " 1.5"}},
	}
	for _, tc := range cases {
		got := splitCommas(tc.in)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("splitCommas(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseFloats(t *testing.T) {
	cases := []struct {
		in      string
		want    []float64
		wantErr bool
	}{
		{in: "0,1,2", want: []float64{0, 1, 2}},
		{in: "0.5", want: []float64{0.5}},
		{in: " 0.2 , 0.35 ", want: []float64{0.2, 0.35}},
		{in: "1e-2,-3", want: []float64{0.01, -3}},
		{in: "1,2,", want: []float64{1, 2}}, // trailing comma tolerated
		{in: "", want: []float64{}},
		{in: "1,x", wantErr: true},  // must not sweep an unparseable token as 0
		{in: "1,,2", wantErr: true}, // nor an empty one
		{in: "nan", want: nil},      // parses, but see below
		{in: "1,2,3x", wantErr: true},
	}
	for _, tc := range cases {
		got, err := parseFloats(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("parseFloats(%q) = %v, want an error", tc.in, got)
			}
			continue
		}
		if tc.in == "nan" {
			if err != nil || len(got) != 1 || !math.IsNaN(got[0]) {
				t.Errorf("parseFloats(%q) = %v, %v; want [NaN]", tc.in, got, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseFloats(%q): %v", tc.in, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseFloats(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// coverage is the number this command is read for; a wrong denominator or a
// channel-stride mistake would report a plausible-looking but wrong percentage.
func TestCoverage(t *testing.T) {
	// 10x1 single-channel map, MaxLog2 2.0 => the 0.1-stop threshold is at 12.75/255.
	gm := &gainmap.GainMap{W: 10, H: 1, Channels: 1, Pix: make([]uint8, 10)}
	for i := range gm.Pix {
		gm.Pix[i] = 0 // below threshold
	}
	m := gainmap.Metadata{MaxLog2: [3]float64{2, 2, 2}}
	if got := coverage(gm, m); got != 0 {
		t.Errorf("all-zero map: coverage = %v%%, want 0", got)
	}
	for i := 0; i < 4; i++ {
		gm.Pix[i] = 255
	}
	if got := coverage(gm, m); math.Abs(got-40) > 1e-9 {
		t.Errorf("4 of 10 boosted: coverage = %v%%, want 40", got)
	}
	// Values just under and just over the 0.1-stop line.
	gm.Pix[4], gm.Pix[5] = 12, 13
	if got := coverage(gm, m); math.Abs(got-50) > 1e-9 {
		t.Errorf("threshold boundary: coverage = %v%%, want 50 (12 below, 13 above)", got)
	}
	// A flat map carries no boost at all: reporting a percentage would be a lie.
	if got := coverage(gm, gainmap.Metadata{}); got != 0 {
		t.Errorf("MaxLog2 0: coverage = %v%%, want 0", got)
	}
	// Multi-channel maps must be read with the right stride: channel 0 of every
	// pixel, not the first W*H bytes.
	rgb := &gainmap.GainMap{W: 4, H: 1, Channels: 3, Pix: make([]uint8, 12)}
	rgb.Pix[0], rgb.Pix[1], rgb.Pix[2] = 255, 255, 255 // pixel 0, all three channels
	// Pixels 1..3 have no gain in channel 0. Reading the map without the channel
	// stride would walk into pixel 0's green and blue and report 75%.
	if got := coverage(rgb, m); math.Abs(got-25) > 1e-9 {
		t.Errorf("RGB map: coverage = %v%%, want 25", got)
	}
}

// The two maps gmtest writes must differ only in channel count; if any other dial
// moved, the "single vs rgb" comparison would not be a comparison of that dial.
func TestGmOptsOnlyTogglesTheChannelCount(t *testing.T) {
	o := arw2uhdr.DefaultOptions()
	single, multi := gmOpts(o, false), gmOpts(o, true)
	if single.MultiChannel || !multi.MultiChannel {
		t.Fatalf("MultiChannel not toggled: single=%v multi=%v", single.MultiChannel, multi.MultiChannel)
	}
	single.MultiChannel = true
	if single != multi {
		t.Errorf("gmOpts differs in more than MultiChannel:\n single=%+v\n multi =%+v", single, multi)
	}
	// And the base must be the shipped configuration.
	want := toolopts.GainMap(o)
	want.MultiChannel = true
	if multi != want {
		t.Errorf("gmOpts base = %+v, want the shipped %+v", multi, want)
	}
}

func TestLinearizeIsMonotonicAndDarkensMidtones(t *testing.T) {
	im := imaging.New(1, 1)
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
		t.Errorf("linearize(0.5) = %v, want a value in (0, 0.5)", g)
	}
}
