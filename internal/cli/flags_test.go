package cli

import (
	"errors"
	"flag"
	"io"
	"strings"
	"testing"
)

// parseOptsErr parses args into convertFlags and resolves them, returning the resolve error.
// Unlike parseOpts it does not t.Fatal on a flag-parse error, so it can exercise NaN/Inf inputs.
func parseOptsErr(t *testing.T, args ...string) error {
	t.Helper()
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var cf convertFlags
	cf.register(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	_, err := cf.options()
	return err
}

// TestNumericFlagRangesRejected pins the fix for numeric flags that were accepted and then
// silently clamped downstream: -gainmap-quality 5000 became 100 in image/jpeg, -gainmap-scale 0
// became 1 in gainmap.Compute, and -threshold 9 produced an all-zero gain map. All three used to
// exit 0 with a success line.
func TestNumericFlagRangesRejected(t *testing.T) {
	bad := []struct{ name, flagArgs, want string }{
		{"quality above 100", "-gainmap-quality=5000", "--gainmap-quality 5000 out of range: must be in [1, 100]"},
		{"quality zero", "-gainmap-quality=0", "--gainmap-quality 0 out of range"},
		{"scale zero", "-gainmap-scale=0", "--gainmap-scale 0 out of range: must be in [1, 65536]"},
		{"scale negative", "-gainmap-scale=-2", "--gainmap-scale -2 out of range"},
		{"scale huge", "-gainmap-scale=1000000", "--gainmap-scale 1000000 out of range"},
		{"threshold above luma domain", "-threshold=9", "--threshold 9 out of range: must be in [0, 1]"},
		{"threshold negative", "-threshold=-0.5", "--threshold -0.5 out of range"},
		{"strength negative", "-strength=-1", "--strength -1 out of range: must be in [0, 128)"},
		{"strength at float32 ceiling", "-strength=128", "--strength 128 out of range: must be in [0, 128)"},
		{"strength NaN", "-strength=NaN", "--strength is not a number"},
		{"strength Inf", "-strength=Inf", "--strength +Inf out of range"},
		{"ramp-width negative", "-ramp-width=-0.1", "--ramp-width -0.1 out of range: must be in [0, 1]"},
		{"ramp-width above luma domain", "-ramp-width=2", "--ramp-width 2 out of range"},
		{"max-boost zero", "-max-boost=0", "--max-boost 0 out of range: must be in (0, 128)"},
		{"max-boost negative", "-max-boost=-3", "--max-boost -3 out of range"},
		{"max-boost at float32 ceiling", "-max-boost=128", "--max-boost 128 out of range"},
		{"chroma above 1", "-chroma=1.5", "--chroma 1.5 out of range: must be in [0, 1]"},
		{"chroma negative", "-chroma=-0.2", "--chroma -0.2 out of range"},
		{"boost-curve negative", "-boost-curve=-1", "--boost-curve -1 out of range: must be in [0, 1e+06]"},
		{"boost-curve huge", "-boost-curve=1e9", "--boost-curve 1e+09 out of range"},
		{"raw-lift negative", "-raw-lift=-1", "--raw-lift -1 out of range: must be in [0, 128)"},
		{"raw-lift at float32 ceiling", "-raw-lift=200", "--raw-lift 200 out of range"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			err := parseOptsErr(t, tc.flagArgs)
			var ee *ExitError
			if !errors.As(err, &ee) {
				t.Fatalf("%s: got %v, want an *ExitError", tc.flagArgs, err)
			}
			if ee.Code != ExitUsage {
				t.Errorf("%s: exit code %d, want %d (usage)", tc.flagArgs, ee.Code, ExitUsage)
			}
			if !strings.Contains(ee.Message, tc.want) {
				t.Errorf("%s: message %q does not contain %q", tc.flagArgs, ee.Message, tc.want)
			}
		})
	}
}

// TestNumericFlagRangesAccepted keeps the validation from rejecting legal values, including the
// documented edges: 0 strength (no boost), 0 ramp-width (a hard step), threshold 1.0 (off).
func TestNumericFlagRangesAccepted(t *testing.T) {
	good := []string{
		"-strength=0", "-strength=127.9",
		"-threshold=0", "-threshold=1", "-threshold=0.5",
		"-ramp-width=0", "-ramp-width=1",
		"-max-boost=0.001", "-max-boost=127.9",
		"-chroma=0", "-chroma=1",
		"-boost-curve=0", "-boost-curve=1000000",
		"-raw-lift=0", "-raw-lift=127.9",
		"-gainmap-scale=1", "-gainmap-scale=65536",
		"-gainmap-quality=1", "-gainmap-quality=100",
	}
	for _, arg := range good {
		if err := parseOptsErr(t, arg); err != nil {
			t.Errorf("%s should be accepted, got %v", arg, err)
		}
	}
	if err := parseOptsErr(t); err != nil {
		t.Errorf("defaults should be accepted, got %v", err)
	}
}

// TestBatchJobsRange pins -j, which batch used to fold into max(*jobs, 1).
func TestBatchJobsRange(t *testing.T) {
	for _, arg := range []string{"-j=0", "-j=-1", "-j=100000"} {
		err := RunBatch([]string{arg, t.TempDir()})
		var ee *ExitError
		if !errors.As(err, &ee) || ee.Code != ExitUsage {
			t.Errorf("batch %s: got %v, want a usage ExitError", arg, err)
		} else if !strings.Contains(ee.Message, "-j ") || !strings.Contains(ee.Message, "out of range") {
			t.Errorf("batch %s: message %q", arg, ee.Message)
		}
	}
}
