package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/invis/arw2uhdr/internal/gainmap"
	"github.com/invis/arw2uhdr/internal/imaging"
	"github.com/invis/arw2uhdr/internal/opts"
	"github.com/invis/arw2uhdr/internal/ultrahdr"
)

// The fixtures below are built through the CLI's own flag resolution — parseOpts, then the
// shared stage mappings in internal/opts — so an "-gainmap rgb" fixture is byte-for-byte the
// kind of file `arw2uhdr convert -gainmap rgb` writes. A hand-rolled gainmap.Options would
// let the tests keep passing over a file the product no longer produces.

// compatTestImages returns an SDR base and an HDR rendition of it whose right half is boosted,
// so the gain map carries a real range and the metadata is not degenerate.
func compatTestImages(w, h int) (sdr, hdr *imaging.Image) {
	sdr, hdr = imaging.New(w, h), imaging.New(w, h)
	for y := range h {
		for x := range w {
			i := (y*w + x) * 3
			v := 0.15 + 0.8*float32(x)/float32(w-1)
			boost := float32(1)
			if x > w/2 {
				boost = 4
			}
			for c := range 3 {
				tint := 1 - 0.1*float32(c)
				sdr.Pix[i+c] = v * tint
				hdr.Pix[i+c] = v * tint * boost
			}
		}
	}
	return sdr, hdr
}

// baseJPEG encodes an image as the primary JPEG the gain map is attached to.
func baseJPEG(t *testing.T, im *imaging.Image) []byte {
	t.Helper()
	rgba := image.NewRGBA(image.Rect(0, 0, im.W, im.H))
	for y := range im.H {
		for x := range im.W {
			i := (y*im.W + x) * 3
			to8 := func(v float32) uint8 { return uint8(min(max(v, 0), 1)*254 + 0.5) }
			rgba.SetRGBA(x, y, color.RGBA{to8(im.Pix[i]), to8(im.Pix[i+1]), to8(im.Pix[i+2]), 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, rgba, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatalf("encoding the base JPEG: %v", err)
	}
	return buf.Bytes()
}

// uhdrFixture writes a real Ultra HDR file configured exactly as `convert -gainmap <kind>`
// would configure it, and returns its path.
func uhdrFixture(t *testing.T, kind string) string {
	t.Helper()
	o, err := parseOpts(t, "-gainmap", kind)
	if err != nil {
		t.Fatalf("-gainmap %s: %v", kind, err)
	}
	sdr, hdr := compatTestImages(64, 48)
	gm, meta, err := gainmap.Compute(sdr, hdr, opts.GainMap(o))
	if err != nil {
		t.Fatalf("gainmap.Compute: %v", err)
	}
	data, err := ultrahdr.Encode(baseJPEG(t, sdr), gm, meta, opts.Encode(o))
	if err != nil {
		t.Fatalf("ultrahdr.Encode: %v", err)
	}
	path := filepath.Join(t.TempDir(), "out_"+kind+".jpg")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// captureStdout runs fn with os.Stdout redirected, and returns everything written to it.
//
// A temp file rather than an os.Pipe: a pipe holds 64 KB before the writer blocks, and these
// commands write to os.Stdout synchronously, so a large report would deadlock the test rather
// than fail it.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = f
	fn()
	os.Stdout = saved
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// runCLI captures both streams for one command invocation.
func runCLI(t *testing.T, cmd func([]string) error, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	warn := captureWarnings(t)
	stdout = captureStdout(t, func() { err = cmd(args) })
	return stdout, warn.String(), err
}

// warnPrefix is what every compatibility warning line starts with. It is the marker the tests
// look for on stdout: its presence there is the corruption the stderr rule exists to prevent.
const warnPrefix = "arw2uhdr: warning: "

// TestWarnOutIsStderr pins the routing itself. Everything else here checks what warnCompat
// writes; this checks where it lands, because "to warnOut" is only the right answer for as
// long as warnOut is stderr.
func TestWarnOutIsStderr(t *testing.T) {
	if warnOut != io.Writer(os.Stderr) {
		t.Fatalf("warnOut is %T, want os.Stderr: the gain-map warning must not share the "+
			"stream that -json writes its object to", warnOut)
	}
}

// TestWarnCompatPrintsTheDiagnosisVerbatim checks the text is ultrahdr's own, not a paraphrase,
// and that a file every parser reads produces no line at all.
func TestWarnCompatPrintsTheDiagnosisVerbatim(t *testing.T) {
	for _, w := range []string{
		ultrahdr.WarnElementOnlyXMP,
		ultrahdr.WarnElementOnlyXMPWithISO,
		ultrahdr.WarnMissingRequiredAttrs,
	} {
		buf := captureWarnings(t)
		warnCompat(ultrahdr.Compatibility{Warning: w})
		if got, want := buf.String(), warnPrefix+w+"\n"; got != want {
			t.Errorf("warnCompat wrote\n%q\nwant\n%q", got, want)
		}
	}
	buf := captureWarnings(t)
	warnCompat(ultrahdr.Compatibility{Warning: ""})
	if buf.String() != "" {
		t.Errorf("a universally readable file produced %q, want nothing", buf.String())
	}
}

// TestVerifyReportsBothGainMapKinds is the S1 case: the two --gainmap values produce files with
// genuinely different reader support, and verify used to print "OK" over both.
func TestVerifyReportsBothGainMapKinds(t *testing.T) {
	cases := []struct {
		kind      string
		form      string
		universal bool
		warning   string
	}{
		// The shipped default. Per-channel values cannot be XMP attributes (an attribute holds
		// one value), so libultrahdr's XMP reader cannot see them; the ISO 21496-1 segment the
		// encoder writes is what keeps a current libultrahdr working.
		{"rgb", "element", false, ultrahdr.WarnElementOnlyXMPWithISO},
		// Single-channel values fit in attributes, so every family reads them.
		{"single", "attribute", true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			path := uhdrFixture(t, tc.kind)
			stdout, stderr, err := runCLI(t, runVerify, path)
			if err != nil {
				t.Fatalf("verify: %v", err)
			}
			if !strings.Contains(stdout, "OK: "+path) {
				t.Errorf("stdout does not confirm the file:\n%s", stdout)
			}
			if !strings.Contains(stdout, tc.form+" form") {
				t.Errorf("stdout does not report the %s form:\n%s", tc.form, stdout)
			}
			if !strings.Contains(stdout, "ISO 21496-1") {
				t.Errorf("stdout does not mention ISO 21496-1:\n%s", stdout)
			}
			if !strings.Contains(stdout, "Skia/Chrome/Android") {
				t.Errorf("stdout names no parser family:\n%s", stdout)
			}
			// "libultrahdr XMP-only" is the family that reads attributes and nothing else, so
			// naming it is exactly the difference between the two kinds of file.
			if got := strings.Contains(stdout, "libultrahdr XMP-only"); got != tc.universal {
				t.Errorf("stdout lists libultrahdr XMP-only = %v, want %v:\n%s", got, tc.universal, stdout)
			}
			want := ""
			if tc.warning != "" {
				want = warnPrefix + tc.warning + "\n"
			}
			if stderr != want {
				t.Errorf("stderr =\n%q\nwant\n%q", stderr, want)
			}
		})
	}
}

// decodeOneJSON decodes s as exactly one JSON object and fails if anything follows it. The
// "anything follows it" half is the point: a warning printed to stdout would land there.
func decodeOneJSON(t *testing.T, s string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("stdout is not JSON (%v):\n%s", err, s)
	}
	// A second Decode must hit EOF. Trailing text -- a warning line, a stray Println --
	// surfaces here as a syntax error instead, which is the whole point of the check.
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout carries more than one JSON value (%v); -json must write nothing else:\n%s", err, s)
	}
	return m
}

// TestVerifyJSONStaysParseableAndCarriesTheReport is the stderr rule stated as a test: with
// -json the warning must reach stderr and must not be able to break the object on stdout.
func TestVerifyJSONStaysParseableAndCarriesTheReport(t *testing.T) {
	path := uhdrFixture(t, "rgb")
	stdout, stderr, err := runCLI(t, runVerify, "-json", path)
	if err != nil {
		t.Fatalf("verify -json: %v", err)
	}
	if strings.Contains(stdout, warnPrefix) {
		t.Errorf("the warning line was printed to stdout:\n%s", stdout)
	}
	if !strings.Contains(stderr, ultrahdr.WarnElementOnlyXMPWithISO) {
		t.Errorf("stderr does not carry the warning:\n%s", stderr)
	}

	m := decodeOneJSON(t, stdout)
	if m["valid"] != true {
		t.Errorf(`"valid" = %v, want true`, m["valid"])
	}
	c, ok := m["compatibility"].(map[string]any)
	if !ok {
		t.Fatalf(`no "compatibility" object in %v`, m)
	}
	// The JSON warning is the same text, unescaped by the encoder: a script reading only
	// stdout is exactly the caller who will never see the stderr line.
	if c["warning"] != ultrahdr.WarnElementOnlyXMPWithISO {
		t.Errorf(`compatibility.warning = %q`, c["warning"])
	}
	if c["xmp_form"] != "element" || c["universal"] != false {
		t.Errorf("compatibility = %v, want element form and universal=false", c)
	}
	if c["iso21496_1"] != true {
		t.Errorf("compatibility.iso21496_1 = %v; the encoder writes the ISO segment by default, "+
			"and it is the only reason a current libultrahdr can read an rgb gain map", c["iso21496_1"])
	}
	readers, ok := c["readers"].(map[string]any)
	if !ok {
		t.Fatalf(`no "readers" object in %v`, c)
	}
	if readers["skia"] != true || readers["libultrahdr"] != true || readers["libultrahdr_xmp_only"] != false {
		t.Errorf("readers = %v, want skia and libultrahdr yes, libultrahdr_xmp_only no", readers)
	}
	if el, _ := c["element_only"].([]any); len(el) == 0 {
		t.Errorf("element_only is empty for an rgb gain map: %v", c["element_only"])
	} else if s, _ := el[0].(string); !strings.HasPrefix(s, "hdrgm:") {
		t.Errorf("element_only[0] = %q, want an hdrgm:-prefixed property name", s)
	}
}

// TestVerifyJSONOnASingleChannelFileIsClean guards the other half: the readable file must not
// acquire a warning, and its empty lists must marshal as [] rather than null, so a script can
// test their length without a nil check.
func TestVerifyJSONOnASingleChannelFileIsClean(t *testing.T) {
	path := uhdrFixture(t, "single")
	stdout, stderr, err := runCLI(t, runVerify, "-json", path)
	if err != nil {
		t.Fatalf("verify -json: %v", err)
	}
	if stderr != "" {
		t.Errorf("a universally readable file warned: %q", stderr)
	}
	c, ok := decodeOneJSON(t, stdout)["compatibility"].(map[string]any)
	if !ok {
		t.Fatalf("no compatibility object on stdout:\n%s", stdout)
	}
	if c["warning"] != "" || c["universal"] != true {
		t.Errorf("compatibility = %v, want no warning and universal=true", c)
	}
	for _, k := range []string{"element_only", "missing_attrs"} {
		if _, ok := c[k].([]any); !ok {
			t.Errorf("%s = %v (%T), want an array", k, c[k], c[k])
		}
	}
}

// TestVerifyOnANonUltraHDRFileClaimsNothing pins compatKnown: a file that fails structurally
// never reached the gain-map XMP, so reporting the zero value would state as fact that it has
// no metadata and is readable by nobody.
func TestVerifyOnANonUltraHDRFileClaimsNothing(t *testing.T) {
	sdr, _ := compatTestImages(16, 16)
	path := filepath.Join(t.TempDir(), "plain.jpg")
	if err := os.WriteFile(path, baseJPEG(t, sdr), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runCLI(t, runVerify, "-json", path)
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Code != ExitEncode {
		t.Fatalf("plain JPEG: got %v, want an ExitEncode *ExitError", err)
	}
	m := decodeOneJSON(t, stdout)
	if m["valid"] != false {
		t.Errorf(`"valid" = %v, want false`, m["valid"])
	}
	if _, present := m["compatibility"]; present {
		t.Errorf(`a structurally invalid file reported "compatibility": %v`, m["compatibility"])
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing: there was no gain map to diagnose", stderr)
	}
}

// TestInspectReportsTheSameFactsForAJPEG is S5's third item: the facts must not depend on
// which of the two commands the user happened to run.
func TestInspectReportsTheSameFactsForAJPEG(t *testing.T) {
	for _, kind := range []string{"rgb", "single"} {
		t.Run(kind, func(t *testing.T) {
			path := uhdrFixture(t, kind)
			vOut, vErr, err := runCLI(t, runVerify, "-json", path)
			if err != nil {
				t.Fatalf("verify: %v", err)
			}
			iOut, iErr, err := runCLI(t, runInspect, "-json", path)
			if err != nil {
				t.Fatalf("inspect: %v", err)
			}
			if vErr != iErr {
				t.Errorf("inspect warned %q, verify warned %q", iErr, vErr)
			}
			// Same facts, not necessarily the same formatting: verify writes one line,
			// inspect indents.
			want := decodeOneJSON(t, vOut)["compatibility"]
			got := decodeOneJSON(t, iOut)["compatibility"]
			if !jsonEqual(t, got, want) {
				t.Errorf("inspect reports\n%v\nverify reports\n%v", got, want)
			}
		})
	}
}

// TestInspectStillReadsARWs guards the JPEG branch against swallowing the lens path: the file
// is dispatched on its magic bytes, and an ARW does not start with an SOI marker.
func TestInspectStillReadsARWs(t *testing.T) {
	dir := t.TempDir()
	arw := filepath.Join(dir, "fake.ARW")
	writeFile(t, arw, "II*\x00not-really-a-tiff")
	if isJPEGFile(arw) {
		t.Fatal("a TIFF-magic file was taken for a JPEG")
	}
	err := runInspect([]string{arw})
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Code != ExitLens {
		t.Fatalf("got %v, want ExitLens: an unparseable ARW is still a lens-metadata failure", err)
	}
	// And the other way round: a real Ultra HDR file must not be sent down the lens path.
	if !isJPEGFile(uhdrFixture(t, "rgb")) {
		t.Fatal("an Ultra HDR JPEG was not recognised as a JPEG")
	}
}

// jsonEqual compares two decoded JSON values by re-encoding them, so map ordering cannot make
// two identical reports look different.
func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	ab, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	bb, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(ab, bb)
}
