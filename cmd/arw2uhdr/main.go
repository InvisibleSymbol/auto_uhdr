// Command arw2uhdr converts Sony ARW + camera JPEG pairs into Ultra HDR (JPEG_R)
// images, and inspects/verifies them.
//
// Usage:
//
//	arw2uhdr convert [flags] <input.arw> [input.jpg]   # default command
//	arw2uhdr batch   [flags] <dir|file>...
//	arw2uhdr verify   <file.jpg>
//	arw2uhdr inspect  <file.arw>
//	arw2uhdr extract-gainmap [-o out] [-lift] <file.jpg>
//	arw2uhdr version
//
// If the first argument looks like a file or a flag rather than a known command
// it is treated as convert, so `arw2uhdr photo.arw` still works; anything else is
// reported as an unknown command. Exit codes are a stable contract for scripts:
// 0 ok, 2 usage, 3 input, 4 raw decode, 5 lens metadata, 6 render, 7 encode, 8 write.
package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/invis/arw2uhdr/internal/cli"
)

const version = "1.0.0"

func main() {
	err := cli.Dispatch(os.Args[1:], version)
	if err == nil {
		os.Exit(int(cli.ExitOK))
	}
	var ce *cli.ExitError
	if errors.As(err, &ce) {
		if ce.Message != "" {
			fmt.Fprintln(os.Stderr, "arw2uhdr:", ce.Message)
		}
		os.Exit(int(ce.Code))
	}
	fmt.Fprintln(os.Stderr, "arw2uhdr:", err)
	os.Exit(1)
}
