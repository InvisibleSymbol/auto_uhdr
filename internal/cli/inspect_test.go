package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeProfile is the narrow slice of a parsed lens profile that inspect renders.
type fakeProfile struct{ text string }

func (f fakeProfile) Summary() string { return f.text }

// closedFile returns an *os.File that has been closed, so every write to it fails. It is a
// portable stand-in for a full disk (the measured case was `inspect -json > /dev/full`).
func closedFile(t *testing.T) *os.File {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "sink"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestInspectMissingFileIsInputError pins the fix for inspect reporting ExitLens (5) when the
// file does not exist. 5 means "this ARW has no usable lens profile"; a typo'd filename is an
// input error (3), and scripts branch on the difference.
func TestInspectMissingFileIsInputError(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		path string
	}{
		{"missing file", filepath.Join(dir, "nope.ARW")},
		{"missing directory", filepath.Join(dir, "no", "such", "dir", "x.ARW")},
		{"a directory, not a file", dir},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, args := range [][]string{{tc.path}, {"-json", tc.path}} {
				err := runInspect(args)
				var ee *ExitError
				if !errors.As(err, &ee) {
					t.Fatalf("%v: got %v, want an *ExitError", args, err)
				}
				if ee.Code != ExitInput {
					t.Errorf("%v: exit %d, want %d (%q)", args, ee.Code, ExitInput, ee.Message)
				}
				if !strings.Contains(ee.Message, tc.path) {
					t.Errorf("%v: message %q does not name the path", args, ee.Message)
				}
			}
		})
	}
}

// TestInspectWriteFailureIsExitWrite pins the fix for `return enc.Encode(cp)` handing main.go a
// bare error, which exited 1 -- a code outside the published 0/2/3/4/5/6/7/8 contract.
func TestInspectWriteFailureIsExitWrite(t *testing.T) {
	for _, asJSON := range []bool{true, false} {
		err := writeInspect(closedFile(t), fakeProfile{text: "summary\n"}, asJSON)
		var ee *ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("json=%v: got %v (%T), want an *ExitError; a bare error exits 1", asJSON, err, err)
		}
		if ee.Code != ExitWrite {
			t.Errorf("json=%v: exit %d, want %d", asJSON, ee.Code, ExitWrite)
		}
	}
}

// TestInspectWriteSucceeds checks the ExitWrite wrapper did not break the happy path.
func TestInspectWriteSucceeds(t *testing.T) {
	var sb strings.Builder
	if err := writeInspect(&sb, fakeProfile{text: "lens: 24mm\n"}, false); err != nil {
		t.Fatalf("summary: %v", err)
	}
	if sb.String() != "lens: 24mm\n" {
		t.Errorf("summary wrote %q", sb.String())
	}
	sb.Reset()
	if err := writeInspect(&sb, fakeProfile{text: "ignored"}, true); err != nil {
		t.Fatalf("json: %v", err)
	}
	if !strings.HasSuffix(sb.String(), "\n") {
		t.Errorf("json output %q is not newline-terminated", sb.String())
	}
}
