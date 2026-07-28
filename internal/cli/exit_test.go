package cli

import (
	"errors"
	"fmt"
	"testing"

	"github.com/invis/arw2uhdr"
)

// TestConvertExitMapping covers every stage in the published exit-code contract. convertExit is
// the single place the contract is implemented and it had no test at all, so a stage silently
// falling through to the ExitEncode default would not have been noticed. The claim was not true
// when it was written: StageRegister and StageBaseFix were already mapped by convertExit but
// absent from the table below, so either could have lost its code without a test failing.
func TestConvertExitMapping(t *testing.T) {
	cases := []struct {
		stage arw2uhdr.Stage
		want  ExitCode
	}{
		{arw2uhdr.StageInput, ExitInput},
		{arw2uhdr.StageDecode, ExitDecode},
		{arw2uhdr.StageLens, ExitLens},
		{arw2uhdr.StageRegister, ExitRegister},
		{arw2uhdr.StageBaseFix, ExitBaseFix},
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

	// The mapping and [stageRank] are two halves of the same contract, and nothing linked them.
	// A code convertExit returns but stageRank has not been taught about lands in stageRank's
	// default, which sorts after every real stage, so a batch would report whatever else failed
	// as the earlier problem. Checking this table's targets against stageRank means the next
	// stage cannot be wired into convertExit alone.
	unranked := stageRank(ExitCode(-1))
	for code, stage := range seen {
		if stageRank(code) >= unranked {
			t.Errorf("exit %d (stage %q) is unknown to stageRank, so batch sorts it after every real stage",
				code, stage)
		}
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
		// 9 and 10 rather than a value between lens and render, which is where their stages
		// actually run: renumbering 6-8 would have moved codes that already shipped.
		{"ExitRegister", ExitRegister, 9},
		{"ExitBaseFix", ExitBaseFix, 10},
	} {
		if int(tc.got) != tc.want {
			t.Errorf("%s = %d, want %d (the README publishes these)", tc.name, tc.got, tc.want)
		}
	}
}

// TestStageRankOrdersByPipelinePosition pins the order stageRank imposes rather than the
// integers it returns, so the ranks can be renumbered freely while moving a stage within the
// pipeline has to be a deliberate edit here.
//
// The batch cases in TestBatchExitCodePropagation only reach the two comparisons where numeric
// and pipeline order disagree, because those are the only ones a wrong rule visibly changes.
// Everywhere else the codes still ascend with the pipeline, so a rank that put decode before
// input, or encode before render, would produce the same exit code as the correct rank and no
// behavioural test would move.
func TestStageRankOrdersByPipelinePosition(t *testing.T) {
	// Convert reads the base JPEG before it decodes the raw, so input is genuinely first;
	// registration and base repair sit between lens and render; write is last because it is
	// the only stage that touches the output file.
	pipeline := []struct {
		name string
		code ExitCode
	}{
		{"input", ExitInput},
		{"decode", ExitDecode},
		{"lens", ExitLens},
		{"register", ExitRegister},
		{"basefix", ExitBaseFix},
		{"render", ExitRender},
		{"encode", ExitEncode},
		{"write", ExitWrite},
	}
	for i := 1; i < len(pipeline); i++ {
		prev, cur := pipeline[i-1], pipeline[i]
		if stageRank(prev.code) >= stageRank(cur.code) {
			t.Errorf("stageRank(%s) = %d does not sort before stageRank(%s) = %d",
				prev.name, stageRank(prev.code), cur.name, stageRank(cur.code))
		}
	}

	// Anything stageRank has not been taught about must sort after every real stage, so it
	// cannot displace a stage failure in batchTally.note. ExitUsage and ExitOK are in the list
	// because they are published codes that name no stage.
	last := pipeline[len(pipeline)-1]
	for _, c := range []ExitCode{ExitOK, ExitUsage, ExitCode(-1), ExitCode(99)} {
		if stageRank(c) <= stageRank(last.code) {
			t.Errorf("stageRank(%d) = %d sorts at or before %s (%d); a non-stage code must sort last",
				c, stageRank(c), last.name, stageRank(last.code))
		}
	}
}
