package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/invis/arw2uhdr"
)

// runConvert implements `arw2uhdr convert`.
func runConvert(args []string) error {
	fs := flag.NewFlagSet("convert", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var cf convertFlags
	cf.register(fs)
	output := fs.String("o", "", "output path (default: <jpg-base>_uhdr.jpg)")
	skip := fs.Bool("skip-existing", false, "exit 0 without work if the output exists")
	verify := fs.Bool("verify", false, "fail if the written file's Ultra HDR structure is malformed (the gain-map compatibility report is printed either way)")
	jsonOut := fs.Bool("json", false, "emit a machine-readable JSON result on stdout")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: arw2uhdr convert [flags] <input.arw> [input.jpg]\n\nflags:\n")
		fs.PrintDefaults()
	}
	if stop, err := parseFlags(fs, args); stop {
		return err
	}

	pos := fs.Args()
	if len(pos) < 1 {
		fs.Usage()
		return usageErr("convert: missing <input.arw>")
	}
	arw := pos[0]
	jpg := ""
	if len(pos) > 1 {
		jpg = pos[1]
	} else if jpg = inferJPEG(arw); jpg == "" {
		return inputErr("no paired JPEG found for %s (tried .JPG/.jpg/.JPEG/.jpeg)", arw)
	}
	for _, p := range []string{arw, jpg} {
		if _, err := os.Stat(p); err != nil {
			return inputErr("cannot read %s", p)
		}
	}

	out := *output
	if out == "" {
		out = deriveOutput(jpg)
	}

	// Resolve the flags BEFORE the -skip-existing short-circuit. The other order let a typo
	// survive whenever the output happened to exist -- precisely the batch-rerun case the flag
	// exists for -- so `convert -skip-existing --hdr-mode nonsense photo.ARW` exited 0.
	opts, err := cf.options()
	if err != nil {
		return err
	}

	if *skip {
		if _, err := os.Stat(out); err == nil {
			if *jsonOut {
				_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "skipped", "output": out})
			} else {
				fmt.Println("exists, skipping:", out)
			}
			return nil
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	res, err := arw2uhdr.Convert(ctx, arw2uhdr.Input{ARW: arw, JPEG: jpg, Output: out}, opts)
	if err != nil {
		return convertExit(err)
	}
	// Read the output back and ask which parser families can open it. Unconditional, not gated
	// behind -verify: the shipped default writes a per-channel gain map, which libultrahdr-based
	// tools refuse outright unless the ISO 21496-1 segment saves them, and the person who just
	// ran the conversion is the one who can still choose otherwise. It costs one re-read of a
	// file the OS wrote seconds ago: measured at 2.6 ms mean over 20 runs on the 10.4 MB output
	// of DSC01617.ARW, against the 15.5 s conversion that produced it -- 0.017% of it.
	c, cerr := compatOf(out)
	if cerr != nil && *verify {
		return &ExitError{Code: ExitEncode, Message: "verify failed: " + cerr.Error()}
	}

	if *jsonOut {
		env := map[string]any{"status": "ok", "input_arw": arw, "input_jpg": jpg}
		if compatKnown(c) {
			env["compatibility"] = compatFields(c)
		}
		printJSON(env, res)
	} else {
		fmt.Printf("%s  (%dx%d, %d-ch gain map, max boost %.2f stops, %d KB, %.1fs)\n",
			res.Output, res.Width, res.Height, res.GainMapChannels, res.MaxBoostStops,
			res.OutputBytes/1024, float64(res.ElapsedMs)/1000)
	}
	// Last, so it follows the result line on a terminal -- and on stderr either way, so the
	// -json object on stdout stays the only thing on stdout.
	if cerr != nil {
		warnCompatUnreadable(out, cerr)
	} else {
		warnCompat(c)
	}
	return nil
}

// printJSON merges a Result into an envelope map and writes it as one JSON line.
func printJSON(envelope map[string]any, res *arw2uhdr.Result) {
	b, _ := json.Marshal(res)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for k, v := range m {
		envelope[k] = v
	}
	_ = json.NewEncoder(os.Stdout).Encode(envelope)
}

func inferJPEG(arwPath string) string {
	base := strings.TrimSuffix(arwPath, filepath.Ext(arwPath))
	for _, ext := range []string{".JPG", ".jpg", ".JPEG", ".jpeg"} {
		if _, err := os.Stat(base + ext); err == nil {
			return base + ext
		}
	}
	return ""
}

func deriveOutput(jpgPath string) string {
	return strings.TrimSuffix(jpgPath, filepath.Ext(jpgPath)) + "_uhdr.jpg"
}
