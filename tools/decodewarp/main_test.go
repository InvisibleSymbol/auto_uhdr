package main

import (
	"testing"

	"github.com/invis/arw2uhdr/internal/color"
	"github.com/invis/arw2uhdr/internal/imaging"
)

// -linear decodes scene-linear and this is the only thing that makes the PNG
// viewable; if it skipped a channel or a pixel the output would look tinted.
func TestEncodeSRGBInPlaceCoversEveryChannel(t *testing.T) {
	im := imaging.New(2, 2)
	for p := 0; p < 4; p++ {
		im.Pix[p*3] = 0
		im.Pix[p*3+1] = 0.5
		im.Pix[p*3+2] = 1
	}
	encodeSRGBInPlace(im)
	for p := 0; p < 4; p++ {
		if got := im.Pix[p*3]; got != 0 {
			t.Errorf("pixel %d red: %v, want 0", p, got)
		}
		if got, want := im.Pix[p*3+1], color.SRGBEncode(0.5); got != want {
			t.Errorf("pixel %d green: %v, want %v", p, got, want)
		}
		if got := im.Pix[p*3+2]; got < 0.999 || got > 1.001 {
			t.Errorf("pixel %d blue: %v, want 1", p, got)
		}
	}
	if im.Pix[4] <= 0.5 {
		t.Errorf("linear 0.5 encoded to %v, want >0.5 (sRGB lifts midtones)", im.Pix[4])
	}
}
