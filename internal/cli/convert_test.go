package cli

import (
	"errors"
	"os"
	"testing"
)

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
