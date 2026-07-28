package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/invis/arw2uhdr"
)

// fakeConverter stands in for *arw2uhdr.Converter so the pool can be exercised without a RAW
// decode. fail maps an ARW base name to the error Convert should return for it.
type fakeConverter struct {
	mu   sync.Mutex
	fail map[string]error
	seen []string
}

func (f *fakeConverter) Convert(ctx context.Context, in arw2uhdr.Input) (*arw2uhdr.Result, error) {
	f.mu.Lock()
	f.seen = append(f.seen, filepath.Base(in.ARW))
	err := f.fail[filepath.Base(in.ARW)]
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if cerr := ctx.Err(); cerr != nil {
		return nil, &arw2uhdr.StageError{Stage: arw2uhdr.StageDecode, Err: cerr}
	}
	return &arw2uhdr.Result{Output: in.Output, ElapsedMs: 1}, nil
}

// inputs builds n throwaway pairs whose outputs live in dir.
func inputs(dir string, names ...string) []arw2uhdr.Input {
	pairs := make([]arw2uhdr.Input, 0, len(names))
	for _, n := range names {
		pairs = append(pairs, arw2uhdr.Input{
			ARW:    filepath.Join(dir, n+".ARW"),
			JPEG:   filepath.Join(dir, n+".JPG"),
			Output: filepath.Join(dir, n+"_uhdr.jpg"),
		})
	}
	return pairs
}

func stageErr(s arw2uhdr.Stage) error {
	return &arw2uhdr.StageError{Stage: s, Err: fmt.Errorf("synthetic %s failure", s)}
}

// TestBatchTallyCountsOnlySuccesses pins the fix for the summary line deriving "ok" as
// len(pairs)-nFail, which put every skipped and every abandoned pair in the ok bucket.
func TestBatchTallyCountsOnlySuccesses(t *testing.T) {
	dir := t.TempDir()
	pairs := inputs(dir, "A", "B", "C", "D", "E")
	conv := &fakeConverter{fail: map[string]error{"B.ARW": stageErr(arw2uhdr.StageRender)}}

	// C's output already exists, so -skip-existing skips it.
	writeFile(t, filepath.Join(dir, "C_uhdr.jpg"), "already here")

	got := runBatchPairs(context.Background(), conv, pairs, 2, true)
	// sample is A's output: the successes are A, D and E, and the rule is the lowest path,
	// not whichever of the two workers happened to finish first.
	want := batchTally{ok: 3, failed: 1, skipped: 1, abandoned: 0, code: ExitRender,
		sample: filepath.Join(dir, "A_uhdr.jpg")}
	if got != want {
		t.Errorf("tally = %+v, want %+v", got, want)
	}
	if n := got.ok + got.failed + got.skipped + got.abandoned; n != len(pairs) {
		t.Errorf("buckets sum to %d, want %d (every pair must land in exactly one)", n, len(pairs))
	}
	if s := got.summary(); s != "3 ok, 1 failed, 1 skipped" {
		t.Errorf("summary = %q, want %q", s, "3 ok, 1 failed, 1 skipped")
	}
}

// TestBatchCompatSampleIsDeterministic checks the file the run's single gain-map compatibility
// check inspects does not depend on how the pool scheduled: with 8 workers racing, "whichever
// finished first" would make a batch report its warning against a different file each run.
func TestBatchCompatSampleIsDeterministic(t *testing.T) {
	dir := t.TempDir()
	pairs := inputs(dir, "E", "D", "C", "B", "A") // deliberately not in sorted order
	want := filepath.Join(dir, "A_uhdr.jpg")
	for i := range 16 {
		got := runBatchPairs(context.Background(), &fakeConverter{}, pairs, 8, false)
		if got.sample != want {
			t.Fatalf("run %d: sample = %q, want %q", i, got.sample, want)
		}
	}
	// Nothing converted means nothing to inspect, and warnBatchCompat must not try.
	empty := runBatchPairs(context.Background(), &fakeConverter{}, nil, 2, false)
	if empty.sample != "" {
		t.Errorf("sample = %q for an empty batch, want empty", empty.sample)
	}
	buf := captureWarnings(t)
	warnBatchCompat(empty.sample)
	if buf.String() != "" {
		t.Errorf("warnBatchCompat(\"\") printed %q, want nothing", buf.String())
	}
}

// TestBatchCancelledPairsAreNotOk covers the Ctrl-C case the review calls out: a 200-image run
// interrupted early used to report almost all of them as converted, and exit 0.
func TestBatchCancelledPairsAreNotOk(t *testing.T) {
	dir := t.TempDir()
	pairs := inputs(dir, "A", "B", "C", "D", "E", "F")
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // interrupted before any pair starts

	conv := &fakeConverter{}
	got := runBatchPairs(ctx, conv, pairs, 2, false)
	if got.ok != 0 {
		t.Errorf("ok = %d, want 0; nothing ran under a cancelled context", got.ok)
	}
	if got.abandoned != len(pairs) {
		t.Errorf("abandoned = %d, want %d", got.abandoned, len(pairs))
	}
	if len(conv.seen) != 0 {
		t.Errorf("converted %v under a cancelled context, want none", conv.seen)
	}
	if s := got.summary(); s != "0 ok, 0 failed, 6 not started: interrupted" {
		t.Errorf("summary = %q", s)
	}
	var ee *ExitError
	if err := got.exit(); !errors.As(err, &ee) {
		t.Errorf("interrupted run returned %v, want a non-zero ExitError", err)
	}
}

// TestBatchExitCodePropagation pins the fix for batch returning ExitEncode for every failure,
// discarding the stage codes the README publishes as a scripting contract.
func TestBatchExitCodePropagation(t *testing.T) {
	cases := []struct {
		name string
		fail map[string]error
		want ExitCode
	}{
		{"decode", map[string]error{"A.ARW": stageErr(arw2uhdr.StageDecode)}, ExitDecode},
		{"lens", map[string]error{"A.ARW": stageErr(arw2uhdr.StageLens)}, ExitLens},
		{"input", map[string]error{"A.ARW": stageErr(arw2uhdr.StageInput)}, ExitInput},
		{"render", map[string]error{"A.ARW": stageErr(arw2uhdr.StageRender)}, ExitRender},
		{"encode", map[string]error{"A.ARW": stageErr(arw2uhdr.StageEncode)}, ExitEncode},
		{"write", map[string]error{"A.ARW": stageErr(arw2uhdr.StageWrite)}, ExitWrite},
		{"unstaged error falls back to encode", map[string]error{"A.ARW": errors.New("plain")}, ExitEncode},
		{
			"differing codes take the earliest stage",
			map[string]error{
				"A.ARW": stageErr(arw2uhdr.StageWrite),
				"B.ARW": stageErr(arw2uhdr.StageDecode),
				"C.ARW": stageErr(arw2uhdr.StageEncode),
			},
			ExitDecode,
		},
		// The case above is satisfied by either rule: decode (4) is both the earliest stage and
		// the lowest code. The two below are not. Registration and base repair run between lens
		// and render but took the next free codes (9 and 10), so here the earliest stage carries
		// the numerically larger one, and note comparing codes instead of [stageRank] reports
		// ExitWrite and ExitRender -- a script told to look at the write path for a run that
		// never got past registration.
		{
			"register beats write, though its code is higher",
			map[string]error{
				"A.ARW": stageErr(arw2uhdr.StageWrite),
				"B.ARW": stageErr(arw2uhdr.StageRegister),
			},
			ExitRegister,
		},
		{
			"basefix beats render, though its code is higher",
			map[string]error{
				"A.ARW": stageErr(arw2uhdr.StageBaseFix),
				"B.ARW": stageErr(arw2uhdr.StageRender),
			},
			ExitBaseFix,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pairs := inputs(dir, "A", "B", "C", "D")
			// Run repeatedly: the rule must not depend on which worker finishes first.
			for i := range 8 {
				got := runBatchPairs(context.Background(), &fakeConverter{fail: tc.fail}, pairs, 4, false)
				err := got.exit()
				var ee *ExitError
				if !errors.As(err, &ee) {
					t.Fatalf("run %d: got %v, want an *ExitError", i, err)
				}
				if ee.Code != tc.want {
					t.Fatalf("run %d: exit %d, want %d", i, ee.Code, tc.want)
				}
			}
		})
	}
}

// TestBatchAllOkExitsZero guards the propagation change against turning clean runs non-zero.
func TestBatchAllOkExitsZero(t *testing.T) {
	dir := t.TempDir()
	got := runBatchPairs(context.Background(), &fakeConverter{}, inputs(dir, "A", "B"), 2, false)
	if got.ok != 2 || got.exit() != nil {
		t.Errorf("tally = %+v, exit = %v; want 2 ok and nil", got, got.exit())
	}
}

// twoDirsSameName builds two sibling directories that each hold NAME.ARW + NAME.JPG -- the
// "one shoot, two memory cards" layout that made `batch -o DIR` silently drop output.
func twoDirsSameName(t *testing.T, name string) (root string, dirA string, dirB string) {
	t.Helper()
	root = t.TempDir()
	for _, sub := range []string{"a", "b"} {
		dir := filepath.Join(root, sub)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, name+".ARW"), "not-a-real-raw")
		writeFile(t, filepath.Join(dir, name+".JPG"), "not-a-real-jpeg")
	}
	return root, filepath.Join(root, "a"), filepath.Join(root, "b")
}

// TestDiscoverPairsRejectsOutputCollision pins the fix for `batch -o DIR` flattening every pair
// onto filepath.Base(out): a/DSC01617.ARW and b/DSC01617.ARW both wrote DIR/DSC01617_uhdr.jpg,
// so the run reported "2 ok" and exit 0 while leaving exactly one file behind.
func TestDiscoverPairsRejectsOutputCollision(t *testing.T) {
	root, dirA, dirB := twoDirsSameName(t, "DSC01617")
	outDir := filepath.Join(root, "out")

	pairs, err := discoverPairs([]string{dirA, dirB}, outDir)
	if err == nil {
		t.Fatalf("discoverPairs returned %d pair(s) and no error; want an error: %q and %q collide on one output",
			len(pairs), pairs[0].Output, pairs[len(pairs)-1].Output)
	}
	for _, want := range []string{
		filepath.Join(dirA, "DSC01617.ARW"),
		filepath.Join(dirB, "DSC01617.ARW"),
		"DSC01617_uhdr.jpg",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("collision error %q does not name %q", err, want)
		}
	}
}

// TestBatchOutputCollisionExitsInput checks the collision surfaces as an input error (exit 3),
// not as a silent success.
func TestBatchOutputCollisionExitsInput(t *testing.T) {
	root, dirA, dirB := twoDirsSameName(t, "DSC01617")
	outDir := filepath.Join(root, "out")

	err := runBatch([]string{"-o", outDir, dirA, dirB})
	var ee *ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("batch -o with colliding names: got %v, want an *ExitError", err)
	}
	if ee.Code != ExitInput {
		t.Errorf("batch -o with colliding names: exit %d, want %d", ee.Code, ExitInput)
	}
	if _, serr := os.Stat(outDir); serr == nil {
		t.Errorf("batch created %s before noticing the collision; it should refuse first", outDir)
	}
}

// TestDiscoverPairsDistinctNamesStillWork guards against the collision check rejecting the
// ordinary case where -o holds several differently-named pairs.
func TestDiscoverPairsDistinctNamesStillWork(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"A", "B", "C"} {
		writeFile(t, filepath.Join(dir, name+".ARW"), "raw")
		writeFile(t, filepath.Join(dir, name+".JPG"), "jpeg")
	}
	outDir := filepath.Join(dir, "out")
	pairs, err := discoverPairs([]string{dir}, outDir)
	if err != nil {
		t.Fatalf("distinct names: %v", err)
	}
	if len(pairs) != 3 {
		t.Fatalf("got %d pairs, want 3", len(pairs))
	}
	for _, p := range pairs {
		if filepath.Dir(p.Output) != outDir {
			t.Errorf("%s: output %s is not under %s", p.ARW, p.Output, outDir)
		}
	}
}
