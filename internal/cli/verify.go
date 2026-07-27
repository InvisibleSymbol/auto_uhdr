package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// runVerify implements `arw2uhdr verify`.
//
// "Valid" was never the whole answer. A file can satisfy every structural check here and still
// be refused by libultrahdr, because the two families of gain-map parser read different halves
// of the same metadata (see compat.go and [ultrahdr.Compatibility]) — so verify used to print
// "OK" over a file that ultrahdr_app exits 255 on. It now reports which readers can open it.
func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "emit a machine-readable JSON result")
	if stop, err := parseFlags(fs, args); stop {
		return err
	}
	if fs.NArg() < 1 {
		return usageErr("verify: missing <file.jpg>")
	}
	path := fs.Arg(0)
	data, err := os.ReadFile(path)
	if err != nil {
		return inputErr("cannot read %s", path)
	}

	c, verr := ultrahdr.VerifyReport(data)
	if *jsonOut {
		res := map[string]any{"file": path, "valid": verr == nil}
		if verr != nil {
			res["error"] = verr.Error()
		}
		if compatKnown(c) {
			res["compatibility"] = compatFields(c)
		}
		_ = json.NewEncoder(os.Stdout).Encode(res)
	}
	// Before the early return: a file can fail the structural check for a reason the
	// compatibility report already explains, and that explanation is the useful half.
	warnCompat(c)
	if verr != nil {
		return &ExitError{Code: ExitEncode, Message: fmt.Sprintf("%s: not a valid Ultra HDR: %v", path, verr)}
	}
	if !*jsonOut {
		fmt.Println("OK:", path)
		writeCompat(os.Stdout, c)
	}
	return nil
}
