package cli

import (
	"errors"
	"fmt"
	"testing"

	"github.com/invis/arw2uhdr"
)

// TestConvertExitMapping covers every stage in the published exit-code contract. convertExit is
// the single place the contract is implemented and it had no test at all, so a stage silently
// falling through to the ExitEncode default would not have been noticed.
func TestConvertExitMapping(t *testing.T) {
	cases := []struct {
		stage arw2uhdr.Stage
		want  ExitCode
	}{
		{arw2uhdr.StageInput, ExitInput},
		{arw2uhdr.StageDecode, ExitDecode},
		{arw2uhdr.StageLens, ExitLens},
		{arw2uhdr.StageRender, ExitRender},
		{arw2uhdr.StageEncode, ExitEncode},
		{arw2uhdr.StageWrite, ExitWrite},
	}

	seen := map[ExitCode]arw2uhdr.Stage{}
	for _, tc := range cases {
		err := &arw2uhdr.StageError{Stage: tc.stage, Err: errors.New("boom")}
		got := convertExit(err)
		if got.Code != tc.want {
			t.Errorf("stage %q maps to exit %d, want %d", tc.stage, got.Code, tc.want)
		}
		if got.Message != err.Error() {
			t.Errorf("stage %q: message %q, want %q", tc.stage, got.Message, err.Error())
		}
		if prev, dup := seen[tc.want]; dup {
			t.Errorf("stages %q and %q both map to exit %d", prev, tc.stage, tc.want)
		}
		seen[tc.want] = tc.stage
	}

	// A stage error buried under wrapping must still be found: batch and convert both hand
	// convertExit whatever came back from the pipeline.
	wrapped := fmt.Errorf("converting pair: %w",
		fmt.Errorf("inner: %w", &arw2uhdr.StageError{Stage: arw2uhdr.StageDecode, Err: errors.New("boom")}))
	if got := convertExit(wrapped); got.Code != ExitDecode {
		t.Errorf("wrapped stage error maps to exit %d, want %d", got.Code, ExitDecode)
	}

	// An error carrying no stage cannot be attributed, so it keeps the ExitEncode default.
	if got := convertExit(errors.New("plain")); got.Code != ExitEncode {
		t.Errorf("unstaged error maps to exit %d, want %d", got.Code, ExitEncode)
	}

	// An unrecognised stage string likewise falls back rather than producing exit 0 or 1.
	if got := convertExit(&arw2uhdr.StageError{Stage: "invented", Err: errors.New("boom")}); got.Code != ExitEncode {
		t.Errorf("unknown stage maps to exit %d, want %d", got.Code, ExitEncode)
	}
}

// TestExitCodeValuesAreStable pins the published numbers. They are a scripting contract, so a
// renumbering must be a deliberate edit to this table and not a side effect of adding a code.
func TestExitCodeValuesAreStable(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  ExitCode
		want int
	}{
		{"ExitOK", ExitOK, 0},
		{"ExitUsage", ExitUsage, 2},
		{"ExitInput", ExitInput, 3},
		{"ExitDecode", ExitDecode, 4},
		{"ExitLens", ExitLens, 5},
		{"ExitRender", ExitRender, 6},
		{"ExitEncode", ExitEncode, 7},
		{"ExitWrite", ExitWrite, 8},
	} {
		if int(tc.got) != tc.want {
			t.Errorf("%s = %d, want %d (the README publishes these)", tc.name, tc.got, tc.want)
		}
	}
}
