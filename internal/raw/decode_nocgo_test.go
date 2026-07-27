//go:build !cgo

// The contract of the !cgo stub: it must be reachable, must not panic, and must fail
// in a way a caller can both read and branch on. The corresponding real-develop tests
// are in decode_cgo_test.go.

package raw

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Decode must return the sentinel — not a nil error, not a panic, not a bare string
// error — for every input, including one that is a perfectly good raw file. Whether
// LibRaw would have liked the file is unknowable in this build, so the answer has to
// be the same for all of them.
func TestDecodeWithoutCGOReturnsErrNoCGO(t *testing.T) {
	tmp := t.TempDir()
	junk := filepath.Join(tmp, "notaraw.txt")
	if err := os.WriteFile(junk, []byte("this is plain text, not a raw file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, path string }{
		{"real sample", samplePath("DSC01617.ARW")},
		{"missing file", filepath.Join(tmp, "does-not-exist.ARW")},
		{"directory", tmp},
		{"non-raw file", junk},
		{"empty path", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			img, meta, err := Decode(c.path, DefaultOpts())
			if err == nil {
				t.Fatalf("Decode(%q) succeeded in a build without cgo", c.path)
			}
			if !errors.Is(err, ErrNoCGO) {
				t.Errorf("Decode(%q) error %v does not wrap ErrNoCGO; callers cannot "+
					"tell a missing toolchain from a bad input", c.path, err)
			}
			if img != nil || meta != nil {
				t.Errorf("Decode(%q) = (%v, %v, err), want (nil, nil, err)", c.path, img, meta)
			}
		})
	}
}

// The message has to explain itself unprompted: this error surfaces to someone who
// most likely does not know the binary was built without cgo, and the first thing they
// will do is read it.
func TestErrNoCGOMessageIsActionable(t *testing.T) {
	msg := ErrNoCGO.Error()
	for _, want := range []string{"cgo", "LibRaw", "CGO_ENABLED=0"} {
		if !strings.Contains(msg, want) {
			t.Errorf("ErrNoCGO = %q, want it to mention %q", msg, want)
		}
	}
	// The wrapped form must name the file, so a failure inside a batch is attributable.
	err := func() error { _, _, e := Decode("/tmp/DSC09999.ARW", DefaultOpts()); return e }()
	if !strings.Contains(err.Error(), "DSC09999.ARW") {
		t.Errorf("wrapped error %q does not name the input file", err)
	}
}

// The pure-Go half of the package must be fully usable without cgo — that is the
// entire point of the split. If any of these stopped working, callers would have no
// reason to link the package at all in a pure-Go build.
func TestPureGoSurfaceWorksWithoutCGO(t *testing.T) {
	if o := DefaultOpts(); !o.UseCameraWB || o.OutputColor != ColorSRGB || o.Demosaic != DemosaicAHD {
		t.Errorf("DefaultOpts() = %+v, want the same defaults as the cgo build", o)
	}
	if (Rect{W: 5472, H: 3648}).Empty() {
		t.Error("Rect.Empty() is wrong in a !cgo build")
	}
	rx100 := frameGeom{RawW: 5504, RawH: 3672, FullW: 5496, FullH: 3672, OutW: 5496, OutH: 3672}
	if got := rx100.mapInset(Rect{X: 12, Y: 12, W: 5472, H: 3648}); got != (Rect{X: 12, Y: 12, W: 5472, H: 3648}) {
		t.Errorf("mapInset = %+v, want the inset unchanged", got)
	}
}
