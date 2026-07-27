// Package cli implements the arw2uhdr command-line front end. Each command is a run*
// function returning an error; an *ExitError carries the process exit code. Keeping the
// logic here (rather than in package main) makes it unit-testable.
//
// Four things are exported, and each has a caller outside the package: [Dispatch] and
// [ExitError]/[ExitCode] for cmd/arw2uhdr, and [RegisterConvertFlags] for tools/showcase,
// which offers the same conversion knobs and must not redefine them. The commands
// themselves are not exported — routing to them is Dispatch's job, and an exported
// RunConvert only invited a second front end that skipped it.
//
// The vocabulary those flags accept — the spellings, their defaults and how each resolves
// onto the pipeline's stage options — lives in internal/opts, shared with the diagnostic
// commands under tools/ so the two cannot disagree about what `--hdr-mode raw` means.
package cli

import (
	"errors"
	"flag"
	"fmt"

	"github.com/invis/arw2uhdr"
)

// ExitCode is the process exit status. The values are a stable scripting contract.
type ExitCode int

// The published exit codes. The values are fixed; 1 is deliberately absent, so an exit 1 always
// means an error escaped this mapping. Codes 3-8 ascend with the pipeline, which is what lets
// batch pick the earliest failing stage when its pairs fail at different points.
const (
	ExitOK     ExitCode = 0 // success
	ExitUsage  ExitCode = 2 // bad flags, unknown command, missing arguments
	ExitInput  ExitCode = 3 // an input file is missing or unreadable
	ExitDecode ExitCode = 4 // raw develop
	ExitLens   ExitCode = 5 // embedded lens metadata
	ExitRender ExitCode = 6 // HDR rendition
	ExitEncode ExitCode = 7 // gain map + Ultra HDR container
	ExitWrite  ExitCode = 8 // writing the output
)

// ExitError pairs an exit code with an optional message for stderr.
type ExitError struct {
	Code    ExitCode
	Message string
}

func (e *ExitError) Error() string { return e.Message }

func usageErr(format string, a ...any) *ExitError {
	return &ExitError{Code: ExitUsage, Message: fmt.Sprintf(format, a...)}
}

func inputErr(format string, a ...any) *ExitError {
	return &ExitError{Code: ExitInput, Message: fmt.Sprintf(format, a...)}
}

// convertExit maps a pipeline error to the exit code for its stage.
func convertExit(err error) *ExitError {
	code := ExitEncode
	var se *arw2uhdr.StageError
	if errors.As(err, &se) {
		switch se.Stage {
		case arw2uhdr.StageDecode:
			code = ExitDecode
		case arw2uhdr.StageLens:
			code = ExitLens
		case arw2uhdr.StageInput:
			code = ExitInput
		case arw2uhdr.StageRender:
			code = ExitRender
		case arw2uhdr.StageEncode:
			code = ExitEncode
		case arw2uhdr.StageWrite:
			code = ExitWrite
		}
	}
	return &ExitError{Code: code, Message: err.Error()}
}

// parseFlags parses args into fs and reports whether the caller should stop.
//
// -h/-help is a request that succeeded, not a usage error: flag returns flag.ErrHelp after
// fs.Usage has already printed, so map that to (stop=true, err=nil) and exit 0. `arw2uhdr -h`
// has always exited 0 while `arw2uhdr convert -h` exited 2, and main.go points users at exactly
// that second form. Any other parse failure is ExitUsage with an empty message, because flag has
// already written the reason and the usage block to fs's output.
func parseFlags(fs *flag.FlagSet, args []string) (stop bool, err error) {
	if perr := fs.Parse(args); perr != nil {
		if errors.Is(perr, flag.ErrHelp) {
			return true, nil
		}
		return true, &ExitError{Code: ExitUsage}
	}
	return false, nil
}
