package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// silenceStderr points os.Stderr at /dev/null for the duration of the test, since the usage
// blocks and flag's own diagnostics would otherwise drown the output.
func silenceStderr(t *testing.T) {
	t.Helper()
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = devNull
	t.Cleanup(func() {
		os.Stderr = saved
		_ = devNull.Close()
	})
}

// TestUnknownCommandIsUsageError pins the fix for an unrecognised first word falling through to
// convert. `arw2uhdr covnert photo.ARW` used to report "cannot read covnert" and exit 3: the
// typo became the ARW and the real ARW became the JPEG argument.
func TestUnknownCommandIsUsageError(t *testing.T) {
	silenceStderr(t)
	for _, args := range [][]string{
		{"covnert", "/tmp/photo.ARW"},
		{"batchh"},
		{"conver", "-o", "out.jpg", "in.ARW"},
		{"inspekt", "x.ARW"},
		{"extract-gain-map", "x.jpg"}, // the real name is extract-gainmap
	} {
		err := Dispatch(args, "test")
		var ee *ExitError
		if !errors.As(err, &ee) {
			t.Errorf("%v: got %v, want an *ExitError", args, err)
			continue
		}
		if ee.Code != ExitUsage {
			t.Errorf("%v: exit %d, want %d (%q)", args, ee.Code, ExitUsage, ee.Message)
		}
		if want := "unknown command: " + args[0]; ee.Message != want {
			t.Errorf("%v: message %q, want %q", args, ee.Message, want)
		}
	}
}

// TestBareFileStillConverts guards the fix against breaking `arw2uhdr photo.arw`, the shorthand
// main.go documents. These all reach convert, which then fails on its own terms (exit 3 for a
// missing input) -- the point is that they are not rejected as unknown commands.
func TestBareFileStillConverts(t *testing.T) {
	silenceStderr(t)
	dir := t.TempDir()
	existing := writeFile(t, filepath.Join(dir, "DSC1.ARW"), "raw")
	writeFile(t, filepath.Join(dir, "DSC1.JPG"), "jpeg")
	extless := writeFile(t, filepath.Join(dir, "noextension"), "raw")

	for _, args := range [][]string{
		{"photo.arw"},                 // known extension, does not exist
		{"photo.ARW"},                 // case-insensitive
		{"./photo.arw"},               // relative path
		{filepath.Join(dir, "x.arw")}, // absolute path
		{"-o", "out.jpg", "photo.arw"},
		{"-json", "photo.arw"},
		{existing},
		{extless},
	} {
		err := Dispatch(args, "test")
		var ee *ExitError
		if errors.As(err, &ee) && ee.Code == ExitUsage && ee.Message != "" {
			t.Errorf("%v: rejected as %q; this is a convert invocation, not a command", args, ee.Message)
		}
	}
}

// TestLooksLikeConvertInvocation documents the rule directly.
func TestLooksLikeConvertInvocation(t *testing.T) {
	dir := t.TempDir()
	onDisk := writeFile(t, filepath.Join(dir, "bareword"), "x")

	cases := []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"covnert", "photo.arw"}, false},
		{[]string{"batchh"}, false},
		{[]string{"verifyy"}, false},
		{[]string{"-o", "x.jpg", "photo.arw"}, true},
		{[]string{"-h"}, true},
		{[]string{"photo.arw"}, true},
		{[]string{"PHOTO.ARW"}, true},
		{[]string{"photo.dng"}, true}, // any extension: commands are bare words
		{[]string{"./photo"}, true},
		{[]string{"/abs/photo"}, true},
		{[]string{"a/b"}, true},
		{[]string{onDisk}, true},      // extension-less, but it exists
		{[]string{"bareword"}, false}, // same name, not in the working directory
	}
	for _, tc := range cases {
		if got := LooksLikeConvertInvocation(tc.args); got != tc.want {
			t.Errorf("LooksLikeConvertInvocation(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

// TestDispatchKnownCommands checks the routing table, including that top-level help and version
// exit 0 while a bare invocation is a usage error.
func TestDispatchKnownCommands(t *testing.T) {
	silenceStderr(t)
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}, {"version"}, {"--version"}, {"-version"}} {
		if err := Dispatch(args, "test"); err != nil {
			t.Errorf("%v: got %v, want nil (exit 0)", args, err)
		}
	}
	err := Dispatch(nil, "test")
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Code != ExitUsage {
		t.Errorf("no arguments: got %v, want a usage ExitError", err)
	}
	// Each subcommand must reach its own flag parser, not convert's.
	for _, args := range [][]string{
		{"convert", "-no-such-flag"},
		{"batch", "-no-such-flag"},
		{"verify", "-no-such-flag"},
		{"inspect", "-no-such-flag"},
		{"extract-gainmap", "-no-such-flag"},
	} {
		if err := Dispatch(args, "test"); !errors.As(err, &ee) || ee.Code != ExitUsage {
			t.Errorf("%v: got %v, want a usage ExitError from %s's own flag set", args, err, args[0])
		}
	}
}
