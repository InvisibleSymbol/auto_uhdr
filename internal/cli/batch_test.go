package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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

	err := RunBatch([]string{"-o", outDir, dirA, dirB})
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
