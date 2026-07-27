package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// Gain-map metadata is not read the same way by every Ultra HDR parser, and the divergence is
// invisible in the file: the default per-channel output opens in Chrome and on Android and is
// refused by libultrahdr with "could not find attribute hdrgm:GainMapMax". internal/ultrahdr
// diagnoses that (see [ultrahdr.Compatibility]); this file's job is to put the diagnosis in
// front of whoever ran the command, under two rules that hold for every command here:
//
//   - The warning is ultrahdr's own text, printed verbatim. A CLI paraphrase would be a second
//     copy of the diagnosis, free to drift from the encoder that earned it.
//   - It goes to warnOut — stderr — in every output mode. -json writes one object to stdout,
//     and anything else on that stream turns a parseable result into a parse error.

// compatOf reads an encoded file back and reports which parser families can read its gain map.
// The error is VerifyReport's: a malformed container, or a file that is not one at all.
func compatOf(path string) (ultrahdr.Compatibility, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return ultrahdr.Compatibility{}, err
	}
	return ultrahdr.VerifyReport(data)
}

// compatKnown reports whether c carries an actual finding.
//
// VerifyReport returns the zero Compatibility when the container fails structurally, before
// there is any gain-map XMP to judge — and a zero report renders as "no hdrgm metadata,
// readable by nobody", which is a claim about the file that nothing ever checked. Anything
// that did reach the XMP sets at least one of these.
func compatKnown(c ultrahdr.Compatibility) bool {
	return c.XMPForm != ultrahdr.PropAbsent || c.HasISO21496 || len(c.MissingAttrs) > 0
}

// warnCompat prints c.Warning to the warning stream, verbatim, and prints nothing when every
// parser family can read the file.
func warnCompat(c ultrahdr.Compatibility) {
	if c.Warning == "" {
		return
	}
	_, _ = fmt.Fprintf(warnOut, "arw2uhdr: warning: %s\n", c.Warning)
}

// warnCompatUnreadable reports that the compatibility check itself could not run.
//
// Staying silent is not an option: the check exists precisely because a file's readability is
// not apparent from the fact that it was written, so printing nothing would read as "nothing
// wrong". It is a warning and not an error — the conversion did what it was asked; only the
// diagnosis is missing — and `convert -verify` is still the way to make that fatal.
func warnCompatUnreadable(path string, err error) {
	_, _ = fmt.Fprintf(warnOut, "arw2uhdr: warning: cannot check %s for gain-map compatibility: %v\n", path, err)
}

// writeCompat prints the human-readable report: the one-line summary ultrahdr renders itself,
// then the properties behind it whenever something is off, so the reader can see which
// metadata is in which form rather than only that "something" is.
//
// The warning is deliberately not part of this: warnCompat puts it on stderr, so a caller can
// send this block to stdout without having to think about the -json rule.
func writeCompat(w io.Writer, c ultrahdr.Compatibility) {
	_, _ = fmt.Fprintf(w, "  %s\n", c)
	if len(c.ElementOnly) > 0 {
		_, _ = fmt.Fprintf(w, "  element form only: %s\n", strings.Join(prefixHDRGM(c.ElementOnly), ", "))
	}
	if len(c.MissingAttrs) > 0 {
		_, _ = fmt.Fprintf(w, "  not readable as an XMP attribute: %s\n", strings.Join(prefixHDRGM(c.MissingAttrs), ", "))
	}
}

// compatFields renders c for -json. Every field of the report is here, including the warning:
// the JSON consumer is a script, and a script that only learns of the problem from a stderr
// line it is not reading learns of it never.
func compatFields(c ultrahdr.Compatibility) map[string]any {
	return map[string]any{
		"xmp_form":      c.XMPForm.String(),
		"iso21496_1":    c.HasISO21496,
		"element_only":  prefixHDRGM(c.ElementOnly),
		"missing_attrs": prefixHDRGM(c.MissingAttrs),
		"readers": map[string]any{
			"skia":                 c.Skia,
			"libultrahdr":          c.LibUltraHDR,
			"libultrahdr_xmp_only": c.LibUltraHDRXMP,
		},
		"universal": c.Universal(),
		"summary":   c.String(),
		"warning":   c.Warning,
	}
}

// prefixHDRGM re-attaches the hdrgm: prefix. The parser matches on namespace URI, so it works
// in local names, but the spec and every reader's error message spell these with the prefix,
// and a name printed here is a name the reader is about to be searched for.
//
// The result is never nil, so an empty list marshals as [] rather than null: a script testing
// `.element_only | length` should not have to special-case the good file.
func prefixHDRGM(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, "hdrgm:"+n)
	}
	return out
}
