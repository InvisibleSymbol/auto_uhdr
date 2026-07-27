package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Dispatch routes a command line to the right Run* function and returns its error. It lives
// here rather than in package main for the reason given in the package doc: so it can be
// unit-tested. args is the argument list with the program name already stripped.
func Dispatch(args []string, version string) error {
	cmd := ""
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "convert":
		return runConvert(args[1:])
	case "batch":
		return runBatch(args[1:])
	case "verify":
		return runVerify(args[1:])
	case "inspect":
		return runInspect(args[1:])
	case "extract-gainmap":
		return runExtractGainMap(args[1:])
	case "version", "--version", "-version":
		fmt.Println("arw2uhdr", version)
		return nil
	case "help", "-h", "--help":
		usage(os.Stderr, version)
		return nil
	case "":
		usage(os.Stderr, version)
		return &ExitError{Code: ExitUsage}
	}
	// An unrecognised first word used to fall straight through to convert, so a typo was
	// silently read as a filename: `arw2uhdr covnert photo.ARW` reported "cannot read covnert"
	// and exit 3, because "covnert" became the ARW and the real ARW became the JPEG. Only take
	// the convert path when the arguments actually look like one.
	if looksLikeConvertInvocation(args) {
		return runConvert(args)
	}
	usage(os.Stderr, version)
	return usageErr("unknown command: %s", cmd)
}

// looksLikeConvertInvocation reports whether args reads as a bare convert invocation --
// `arw2uhdr photo.arw`, `arw2uhdr -o out.jpg photo.arw` -- rather than a mistyped command.
//
// The test is on the first argument, since that is the word that would otherwise be the
// command: a leading dash means it is one of convert's flags; a path separator or a file
// extension means it is a filename (every command is a bare word, and none contains a dot);
// failing those, an extension-less name still counts if such a file really exists.
func looksLikeConvertInvocation(args []string) bool {
	if len(args) == 0 {
		return false
	}
	first := args[0]
	switch {
	case strings.HasPrefix(first, "-"):
		return true
	case strings.ContainsRune(first, '/'), strings.ContainsRune(first, filepath.Separator):
		return true
	case filepath.Ext(first) != "":
		return true
	}
	_, err := os.Stat(first)
	return err == nil
}

// usage writes the top-level help.
func usage(w io.Writer, version string) {
	_, _ = fmt.Fprintf(w, `arw2uhdr %s — Sony ARW + JPEG → Ultra HDR (JPEG_R)

usage:
  arw2uhdr convert [flags] <input.arw> [input.jpg]      convert a pair (default command)
  arw2uhdr batch   [flags] <dir|file>...                convert every paired ARW under paths
  arw2uhdr verify  <file.jpg>                           check Ultra HDR structure and reader compatibility
  arw2uhdr inspect <file.arw|file.jpg>                  lens profile of an ARW, gain-map report of a JPEG
  arw2uhdr extract-gainmap [-o out] [-lift] <file.jpg>  write out the embedded gain map
  arw2uhdr version                                      print version

Run "arw2uhdr convert -h" or "arw2uhdr batch -h" for command flags.
`, version)
}
