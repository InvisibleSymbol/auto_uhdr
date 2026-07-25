package main

import (
	"testing"

	"github.com/invis/arw2uhdr/internal/sonylens"
)

// This command exists to compare specific warp settings, so an argument that does
// not mean what the caller thinks it means invalidates the comparison silently.
func TestParseWarpArgs(t *testing.T) {
	def := sonylens.DefaultWarp()
	cases := []struct {
		name    string
		args    []string
		want    sonylens.WarpConfig
		wantErr bool
	}{
		{name: "no arguments keeps the defaults", args: nil, want: def},
		{name: "empty slice keeps the defaults", args: []string{}, want: def},
		{name: "crop only", args: []string{"1.05"}, want: sonylens.WarpConfig{CropScale: 1.05, ApplyCA: def.ApplyCA}},
		{name: "crop with spaces", args: []string{" 1.05 "}, want: sonylens.WarpConfig{CropScale: 1.05, ApplyCA: def.ApplyCA}},
		{name: "ca on as 1", args: []string{"1", "1"}, want: sonylens.WarpConfig{CropScale: 1, ApplyCA: true}},
		{name: "ca on as ca=1", args: []string{"1", "ca=1"}, want: sonylens.WarpConfig{CropScale: 1, ApplyCA: true}},
		{name: "ca off as 0", args: []string{"1", "0"}, want: sonylens.WarpConfig{CropScale: 1, ApplyCA: false}},
		{name: "ca off as ca=0", args: []string{"1", "ca=0"}, want: sonylens.WarpConfig{CropScale: 1, ApplyCA: false}},

		{name: "a junk crop is an error, not the default", args: []string{"big"}, wantErr: true},
		{name: "a zero crop is an error", args: []string{"0"}, wantErr: true},
		{name: "a negative crop is an error", args: []string{"-1"}, wantErr: true},
		{name: "a junk ca is an error, not off", args: []string{"1", "yes"}, wantErr: true},
		{name: "ca=true is an error, not off", args: []string{"1", "true"}, wantErr: true},
		{name: "extra arguments are an error", args: []string{"1", "1", "1"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseWarpArgs(tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseWarpArgs(%q) = %+v; want an error", tc.args, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseWarpArgs(%q): %v", tc.args, err)
			}
			if got != tc.want {
				t.Errorf("parseWarpArgs(%q) = %+v, want %+v", tc.args, got, tc.want)
			}
		})
	}
}
