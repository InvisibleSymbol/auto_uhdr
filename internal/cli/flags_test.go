package cli

import (
	"errors"
	"flag"
	"io"
	"strings"
	"testing"

	"github.com/invis/arw2uhdr"
	"github.com/invis/arw2uhdr/internal/opts"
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
		err := runBatch([]string{arg, t.TempDir()})
		var ee *ExitError
		if !errors.As(err, &ee) || ee.Code != ExitUsage {
			t.Errorf("batch %s: got %v, want a usage ExitError", arg, err)
		} else if !strings.Contains(ee.Message, "-j ") || !strings.Contains(ee.Message, "out of range") {
			t.Errorf("batch %s: message %q", arg, ee.Message)
		}
	}
}

// captureWarnings redirects the no-op-flag warning stream for the duration of a test.
func captureWarnings(t *testing.T) *strings.Builder {
	t.Helper()
	var buf strings.Builder
	prev := warnOut
	warnOut = &buf
	t.Cleanup(func() { warnOut = prev })
	return &buf
}

// TestNoOpFlagWarnings pins the fix for flags that were silently inert in some combinations:
// --vignetting with --lens off, --neutralize with --gainmap single, and the raw-mode-only knobs
// outside raw mode. None of them used to say anything.
func TestNoOpFlagWarnings(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"vignetting with lens off", []string{"-vignetting", "-lens", "off"}, "--vignetting has no effect with --lens off"},
		{"neutralize with single gain map", []string{"-neutralize", "-gainmap", "single"}, "--neutralize has no effect with --gainmap single"},
		{"chroma outside raw", []string{"-chroma", "0.9", "-hdr-mode", "highlight"}, "--chroma has no effect outside --hdr-mode raw"},
		{"chroma-track outside raw", []string{"-chroma-track", "-hdr-mode", "develop"}, "--chroma-track has no effect outside --hdr-mode raw"},
		{"boost-curve outside raw", []string{"-boost-curve", "2", "-hdr-mode", "highlight"}, "--boost-curve has no effect outside --hdr-mode raw"},
		{"raw-lift outside raw", []string{"-raw-lift", "1", "-hdr-mode", "highlight"}, "--raw-lift has no effect outside --hdr-mode raw"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureWarnings(t)
			if _, err := parseOpts(t, tc.args...); err != nil {
				t.Fatalf("%v: %v", tc.args, err)
			}
			if !strings.Contains(buf.String(), tc.want) {
				t.Errorf("%v produced warnings %q, want one containing %q", tc.args, buf.String(), tc.want)
			}
		})
	}
}

// TestNoOpFlagWarningsOnlyWhenExplicit is the other half: a flag left at its default must not
// warn, and a flag set to a value that happens to equal its default must. That is exactly why
// the detection uses flag.Visit rather than comparing against DefaultOptions.
func TestNoOpFlagWarningsOnlyWhenExplicit(t *testing.T) {
	// --chroma untouched, mode highlight: nothing to warn about.
	buf := captureWarnings(t)
	if _, err := parseOpts(t, "-hdr-mode", "highlight"); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "" {
		t.Errorf("unset flags warned: %q", buf.String())
	}

	// --chroma explicitly set to the default value 0.3: still a no-op, so still a warning.
	buf2 := captureWarnings(t)
	if _, err := parseOpts(t, "-hdr-mode", "highlight", "-chroma", "0.3"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf2.String(), "--chroma has no effect") {
		t.Errorf("--chroma set to its default value should still warn; got %q", buf2.String())
	}

	// The effective combinations stay quiet.
	buf3 := captureWarnings(t)
	if _, err := parseOpts(t, "-vignetting", "-neutralize", "-chroma", "0.5", "-raw-lift", "1"); err != nil {
		t.Fatal(err)
	}
	if buf3.String() != "" {
		t.Errorf("flags that do take effect warned: %q", buf3.String())
	}
}

// The enum flags used to carry their own copy of every accepted spelling: a switch in
// options(), a default string in register(), and the alternatives in the help text and in
// the rejection message — four places per flag, none of them checked against the library.
// They now read internal/opts, which the tools under tools/ read too. These tests pin that
// wiring, so a reintroduced literal fails here rather than in a user's output six months on.

// enumFlags is every flag whose value is a spelling from a shared vocabulary table. spell
// reads the resolved option back out through that same table, so a test can compare what
// the flag produced against what was typed without naming any value itself.
var enumFlags = []struct {
	flag  string
	list  string
	names []string
	spell func(arw2uhdr.Options) string
}{
	{"hdr-mode", opts.Modes.List(), spellings(opts.Modes),
		func(o arw2uhdr.Options) string { return opts.Modes.Name(o.Mode) }},
	{"gainmap", opts.GainMaps.List(), spellings(opts.GainMaps),
		func(o arw2uhdr.Options) string { return opts.GainMaps.Name(o.GainMap) }},
	{"demosaic", opts.Demosaics.List(), spellings(opts.Demosaics),
		func(o arw2uhdr.Options) string { return opts.Demosaics.Name(o.Demosaic) }},
	{"lens", opts.Lenses.List(), spellings(opts.Lenses),
		func(o arw2uhdr.Options) string { return opts.Lenses.Name(o.Lens) }},
}

func spellings[T comparable](n opts.Names[T]) []string {
	out := make([]string, 0, len(n.Values()))
	for _, v := range n.Values() {
		out = append(out, n.Name(v))
	}
	return out
}

// registered returns the flag as the CLI defines it, so the test reads the same default
// string and help text the user sees.
func registered(t *testing.T, name string) *flag.Flag {
	t.Helper()
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var cf convertFlags
	cf.register(fs)
	f := fs.Lookup(name)
	if f == nil {
		t.Fatalf("--%s is not registered", name)
	}
	return f
}

// A flag's default value and its help text both come from the table, so neither can
// advertise something the library does not ship. --hdr-mode defaulting to "highlight" long
// after raw-boost shipped is the failure this prevents.
func TestEnumFlagDefaultsComeFromTheSharedTables(t *testing.T) {
	def := arw2uhdr.DefaultOptions()
	for _, ef := range enumFlags {
		f := registered(t, ef.flag)
		if want := ef.spell(def); f.DefValue != want {
			t.Errorf("--%s defaults to %q, but DefaultOptions() selects %q", ef.flag, f.DefValue, want)
		}
		if !strings.Contains(f.Usage, ef.list) {
			t.Errorf("--%s help %q does not list the table's spellings %q", ef.flag, f.Usage, ef.list)
		}
		// Parsing nothing must reproduce the default, i.e. the default string is one the
		// flag itself accepts.
		o, err := parseOpts(t)
		if err != nil {
			t.Fatalf("defaults rejected: %v", err)
		}
		if got := ef.spell(o); got != f.DefValue {
			t.Errorf("--%s unset resolved to %q, but the flag says its default is %q", ef.flag, got, f.DefValue)
		}
	}
}

// Every spelling the shared table accepts is accepted by the flag and lands on the value
// the table names, and nothing else is accepted at all.
func TestEnumFlagsAcceptExactlyTheTableSpellings(t *testing.T) {
	for _, ef := range enumFlags {
		for _, name := range ef.names {
			o, err := parseOpts(t, "-"+ef.flag, name)
			if err != nil {
				t.Errorf("--%s %s rejected: %v", ef.flag, name, err)
				continue
			}
			if got := ef.spell(o); got != name {
				t.Errorf("--%s %s resolved to %q", ef.flag, name, got)
			}
		}
		for _, bad := range []string{"nonsense", strings.ToUpper(ef.names[0]), ""} {
			err := parseOptsErr(t, "-"+ef.flag, bad)
			var ee *ExitError
			if !errors.As(err, &ee) || ee.Code != ExitUsage {
				t.Errorf("--%s %q: got %v, want a usage ExitError", ef.flag, bad, err)
				continue
			}
			// The rejection has to list the alternatives, and list them from the table:
			// the old messages spelled their own, and --demosaic's listed none at all.
			if !strings.Contains(ee.Message, ef.list) {
				t.Errorf("--%s %q: message %q does not offer %q", ef.flag, bad, ee.Message, ef.list)
			}
		}
	}
}
