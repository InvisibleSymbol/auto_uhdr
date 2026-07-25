package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/invis/arw2uhdr/internal/sonylens"
)

// RunInspect implements `arw2uhdr inspect`: dump the embedded Sony lens profile.
func RunInspect(args []string) error {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "emit the parsed correction parameters as JSON")
	if stop, err := parseFlags(fs, args); stop {
		return err
	}
	if fs.NArg() < 1 {
		return usageErr("inspect: missing <file.arw>")
	}
	path := fs.Arg(0)
	// A path we cannot even open is an input error (3), not a lens-metadata error (5). inspect
	// used to report 5 for a typo'd filename, telling scripts "this ARW carries no usable lens
	// profile" -- a different and far more alarming claim than "no such file".
	st, serr := os.Stat(path)
	if serr != nil {
		return inputErr("cannot read %s: %v", path, serr)
	}
	if st.IsDir() {
		return inputErr("cannot read %s: is a directory", path)
	}
	cp, err := sonylens.ReadARW(path)
	if err != nil {
		return &ExitError{Code: ExitLens, Message: fmt.Sprintf("cannot read lens metadata from %s: %v", path, err)}
	}
	return writeInspect(os.Stdout, cp, *jsonOut)
}

// summarizer is what inspect needs from a parsed profile. Keeping the dependency this narrow
// lets the write path be tested without a real ARW.
type summarizer interface{ Summary() string }

// writeInspect renders cp to w, mapping a write failure to ExitWrite (8).
//
// The JSON branch used to `return enc.Encode(cp)` directly, so a failed write surfaced as a
// bare error and main.go exited 1 -- a code outside the published contract. Measured: `inspect
// -json file.ARW > /dev/full` exited 1 with "write /dev/stdout: no space left on device".
func writeInspect(w io.Writer, cp summarizer, asJSON bool) error {
	var err error
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		err = enc.Encode(cp)
	} else {
		_, err = io.WriteString(w, cp.Summary())
	}
	if err != nil {
		return &ExitError{Code: ExitWrite, Message: err.Error()}
	}
	return nil
}
