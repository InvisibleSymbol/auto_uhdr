package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// writeFile is a terse t.Fatal-on-error file writer for fixtures.
func writeFile(t *testing.T, path string, data string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// pairFixture builds a dir holding NAME.ARW + NAME.JPG (contents are irrelevant: every test
// here must fail or return before the pipeline ever decodes them).
func pairFixture(t *testing.T, name string) (dir, arw string) {
	t.Helper()
	dir = t.TempDir()
	arw = writeFile(t, filepath.Join(dir, name+".ARW"), "not-a-real-raw")
	writeFile(t, filepath.Join(dir, name+".JPG"), "not-a-real-jpeg")
	return dir, arw
}

// TestSkipExistingValidatesFirst pins the fix for the -skip-existing early return running before
// cf.options(). `convert -skip-existing --hdr-mode nonsense photo.ARW` used to exit 0 whenever
// the output already existed, so typos survived exactly the batch-rerun the flag exists for.
func TestSkipExistingValidatesFirst(t *testing.T) {
	dir, arw := pairFixture(t, "DSC1")
	writeFile(t, filepath.Join(dir, "DSC1_uhdr.jpg"), "already here")

	for _, bad := range [][]string{
		{"-skip-existing", "-hdr-mode", "nonsense", arw},
		{"-skip-existing", "-gainmap", "bogus", arw},
		{"-skip-existing", "-gainmap-quality", "5000", arw},
		{"-skip-existing", "-threshold", "9", arw},
	} {
		err := RunConvert(bad)
		var ee *ExitError
		if !errors.As(err, &ee) {
			t.Errorf("%v: got %v, want a usage ExitError (the output exists, but the flags are invalid)", bad, err)
			continue
		}
		if ee.Code != ExitUsage {
			t.Errorf("%v: exit code %d, want %d", bad, ee.Code, ExitUsage)
		}
	}

	// A valid invocation still skips.
	if err := RunConvert([]string{"-skip-existing", arw}); err != nil {
		t.Errorf("valid -skip-existing should return nil, got %v", err)
	}
}

// TestHelpExitsZero pins the fix for `arw2uhdr convert -h` exiting 2 while the top-level -h
// exits 0 -- and main.go tells users to run the subcommand form.
func TestHelpExitsZero(t *testing.T) {
	cmds := map[string]func([]string) error{
		"convert":         RunConvert,
		"batch":           RunBatch,
		"verify":          RunVerify,
		"inspect":         RunInspect,
		"extract-gainmap": RunExtractGainMap,
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	stderr := os.Stderr
	os.Stderr = devNull
	defer func() { os.Stderr = stderr }()

	for name, run := range cmds {
		for _, flag := range []string{"-h", "-help"} {
			err := run([]string{flag})
			if err == nil {
				continue
			}
			code := 1
			var ee *ExitError
			if errors.As(err, &ee) {
				code = int(ee.Code)
			}
			t.Errorf("arw2uhdr %s %s exits %d, want 0; requested help is not an error", name, flag, code)
		}
	}
}

// TestUnknownFlagIsStillUsageError makes sure exiting 0 on -h did not also swallow real errors.
func TestUnknownFlagIsStillUsageError(t *testing.T) {
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	stderr := os.Stderr
	os.Stderr = devNull
	defer func() { os.Stderr = stderr }()

	var ee *ExitError
	if err := RunConvert([]string{"-no-such-flag", "x.arw"}); !errors.As(err, &ee) || ee.Code != ExitUsage {
		t.Errorf("unknown flag: got %v, want a usage ExitError", err)
	}
}
