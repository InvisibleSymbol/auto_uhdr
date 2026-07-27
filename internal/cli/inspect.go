package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/invis/arw2uhdr/internal/sonylens"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// runInspect implements `arw2uhdr inspect`: dump the embedded Sony lens profile of an ARW, or
// the gain-map compatibility report of an Ultra HDR JPEG.
func runInspect(args []string) error {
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
	// A JPEG gets the gain-map report instead of a lens profile: inspect answers "what is in
	// this file", and for a converted output that is which readers can open it -- the same
	// facts verify reports, so nobody has to know that only one of the two commands will say.
	// Sniffed from the magic rather than the extension, because the ARW path below answers a
	// JPEG with a lens-metadata error (5), a claim about the camera rather than the argument.
	if isJPEGFile(path) {
		return inspectUltraHDR(os.Stdout, path, *jsonOut)
	}
	cp, err := sonylens.ReadARW(path)
	if err != nil {
		return &ExitError{Code: ExitLens, Message: fmt.Sprintf("cannot read lens metadata from %s: %v", path, err)}
	}
	return writeInspect(os.Stdout, cp, *jsonOut)
}

// isJPEGFile reports whether path starts with the JPEG SOI marker. An unreadable or truncated
// file is not one: the caller's ARW path will produce the better message for those.
func isJPEGFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	var head [2]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return false
	}
	return head[0] == 0xFF && head[1] == 0xD8
}

// inspectUltraHDR reports a JPEG's gain-map compatibility.
//
// The JSON keys are verify's, deliberately: the two commands answer the same question about
// the same file, and a script should not need two parsers to read one report. Like verify, a
// container that will not parse is ExitEncode (7) -- an ordinary JPEG carries no gain map, and
// saying so is the honest answer, not a lens profile it also does not have.
func inspectUltraHDR(w io.Writer, path string, asJSON bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return inputErr("cannot read %s: %v", path, err)
	}
	c, verr := ultrahdr.VerifyReport(data)
	if asJSON {
		res := map[string]any{"file": path, "valid": verr == nil}
		if verr != nil {
			res["error"] = verr.Error()
		}
		if compatKnown(c) {
			res["compatibility"] = compatFields(c)
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return &ExitError{Code: ExitWrite, Message: err.Error()}
		}
	}
	warnCompat(c)
	if verr != nil {
		return &ExitError{Code: ExitEncode, Message: fmt.Sprintf("%s: not a valid Ultra HDR: %v", path, verr)}
	}
	if !asJSON {
		if _, err := fmt.Fprintf(w, "Ultra HDR: %s\n", path); err != nil {
			return &ExitError{Code: ExitWrite, Message: err.Error()}
		}
		writeCompat(w, c)
	}
	return nil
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
