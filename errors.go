package arw2uhdr

import "errors"

// Stage identifies a pipeline step, for error attribution and CLI exit codes.
type Stage string

// The pipeline stages, in the order [Converter.Convert] runs them.
//
// StageRegister and StageBaseFix are newer than the rest: registration became a real
// stage under review finding A2, and base repair arrived with [Options.BaseFix]. A front
// end mapping stages to exit codes should give them their own, and must have a default
// for a stage it does not recognise — a custom stage can report any name it likes.
const (
	StageDecode   Stage = "decode"   // raw develop
	StageLens     Stage = "lens"     // embedded lens correction / metadata
	StageInput    Stage = "input"    // reading/loading the SDR base JPEG
	StageRegister Stage = "register" // residual alignment of the raw to the JPEG grid
	StageBaseFix  Stage = "basefix"  // highlight repair of the SDR base
	StageRender   Stage = "render"   // HDR rendition
	StageEncode   Stage = "encode"   // gain map + Ultra HDR container
	StageWrite    Stage = "write"    // writing the output file
)

// ErrNoLensProfile reports that an ARW parsed correctly but carries no embedded
// distortion parameters, so the default [LensCorrector] has nothing to apply.
// It is distinct from a read/parse failure, which is wrapped and returned as-is.
var ErrNoLensProfile = errors.New("no embedded lens distortion parameters in the ARW")

// StageError wraps an error with the pipeline stage that produced it. Callers can
// use errors.As to recover the Stage (the CLI maps it to an exit code).
type StageError struct {
	Stage Stage
	Err   error
}

func (e *StageError) Error() string { return string(e.Stage) + ": " + e.Err.Error() }
func (e *StageError) Unwrap() error { return e.Err }

// stageErr wraps err in a StageError, or returns nil if err is nil.
func stageErr(s Stage, err error) error {
	if err == nil {
		return nil
	}
	return &StageError{Stage: s, Err: err}
}
