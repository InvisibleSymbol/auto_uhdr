// Command warptest applies the Sony embedded distortion+CA correction (pure Go) to a
// decoded RAW image and writes the corrected result. Used to validate the warp against
// the camera JPEG.
//
// usage: warptest <decoded_raw.png> <file.ARW> <out_corrected.png> [cropScale] [ca=1|0]
package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/sonylens"
)

func main() {
	if len(os.Args) < 4 {
		fmt.Fprintln(os.Stderr, "usage: warptest <raw.png> <file.ARW> <out.png> [cropScale] [ca=1|0]")
		os.Exit(2)
	}
	rawPNG, arw, out := os.Args[1], os.Args[2], os.Args[3]
	cfg, err := parseWarpArgs(os.Args[4:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "args:", err)
		os.Exit(2)
	}

	cp, err := sonylens.ReadARW(arw)
	if err != nil {
		fmt.Fprintln(os.Stderr, "read params:", err)
		os.Exit(1)
	}
	src, err := imaging.LoadImage(rawPNG)
	if err != nil {
		fmt.Fprintln(os.Stderr, "load raw:", err)
		os.Exit(1)
	}
	t0 := time.Now()
	dst := sonylens.Warp(src, cp, cfg)
	dt := time.Since(t0)
	if err := dst.SavePNG8(out); err != nil {
		fmt.Fprintln(os.Stderr, "save:", err)
		os.Exit(1)
	}
	fmt.Printf("warp %dx%d  cropScale=%.3f CA=%v  distN=%d caTotal=%d  %.0fms -> %s\n",
		dst.W, dst.H, cfg.CropScale, cfg.ApplyCA, cp.DistortionN, cp.CATotal,
		float64(dt.Milliseconds()), out)
}

// parseWarpArgs reads the two optional trailing arguments, [cropScale] and
// [ca=1|0], onto the default warp config. Both used to fall back to a default when
// unparseable, so a typo silently warped with settings other than the ones asked
// for — the whole point of this command is to compare specific settings, so a bad
// argument is an error instead.
func parseWarpArgs(args []string) (sonylens.WarpConfig, error) {
	cfg := sonylens.DefaultWarp()
	if len(args) > 2 {
		return cfg, fmt.Errorf("want at most [cropScale] [ca=1|0], got %d extra arguments", len(args))
	}
	if len(args) > 0 {
		v, err := strconv.ParseFloat(strings.TrimSpace(args[0]), 64)
		if err != nil {
			return cfg, fmt.Errorf("cropScale %q is not a number", args[0])
		}
		if v <= 0 {
			return cfg, fmt.Errorf("cropScale %v must be positive", v)
		}
		cfg.CropScale = v
	}
	if len(args) > 1 {
		switch strings.TrimSpace(args[1]) {
		case "1", "ca=1":
			cfg.ApplyCA = true
		case "0", "ca=0":
			cfg.ApplyCA = false
		default:
			return cfg, fmt.Errorf("ca %q: want 1, 0, ca=1 or ca=0", args[1])
		}
	}
	return cfg, nil
}
