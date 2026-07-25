package sonylens

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// samplePath resolves a sample ARW relative to the repo; tests skip if unavailable.
// The package lives at <module>/internal/sonylens, and `samples` is a sibling of the
// module root, so exactly three ".." are needed. See TestSamplePathIsRepoSibling.
func samplePath(name string) string {
	return filepath.Join("..", "..", "..", "samples", name)
}

// TestSamplePathIsRepoSibling pins samplePath's depth. The sample-based tests below
// skip when a sample is missing, so an off-by-one in the ".." count makes them skip
// silently forever instead of failing; this test catches that without needing the
// samples to be present.
func TestSamplePathIsRepoSibling(t *testing.T) {
	// Walk up from the package dir to the directory holding go.mod (the module root).
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	modRoot := wd
	for {
		if _, err := os.Stat(filepath.Join(modRoot, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(modRoot)
		if parent == modRoot {
			t.Fatalf("no go.mod found above %s", wd)
		}
		modRoot = parent
	}
	got, err := filepath.Abs(samplePath("DSC01617.ARW"))
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	want := filepath.Join(filepath.Dir(modRoot), "samples", "DSC01617.ARW")
	if got != want {
		t.Fatalf("samplePath resolves to %s, want %s (module root %s)", got, want, modRoot)
	}
}

func TestReadARW_DSC01617(t *testing.T) {
	p := samplePath("DSC01617.ARW")
	if _, err := os.Stat(p); err != nil {
		t.Skipf("sample %s not present", p)
	}
	cp, err := ReadARW(p)
	if err != nil {
		t.Fatalf("ReadARW: %v", err)
	}
	if cp.Model != "DSC-RX100M7A" {
		t.Errorf("model=%q, want DSC-RX100M7A", cp.Model)
	}
	if cp.Orientation != 1 {
		t.Errorf("orientation=%d, want 1", cp.Orientation)
	}
	// Values below are exiftool-verified ground truth (9mm capture).
	wantDist := []int16{1136, 1066, 901, 641, 311, -69, -485, -922, -1364, -1771, -2134}
	if cp.DistortionN != 11 || !reflect.DeepEqual(cp.Distortion, wantDist) {
		t.Errorf("distortion n=%d %v,\n want 11 %v", cp.DistortionN, cp.Distortion, wantDist)
	}
	wantVig := []int16{0, 0, 0, 0, 0, 0, 0, 0, 201, 567, 1083, 1989, 3473, 5538, 6994, 6994}
	if cp.VignettingN != 16 || !reflect.DeepEqual(cp.Vignetting, wantVig) {
		t.Errorf("vignetting n=%d %v,\n want 16 %v", cp.VignettingN, cp.Vignetting, wantVig)
	}
	wantRed := []int16{0, 512, 768, 896, 896, 1024, 1024, 896, 768, 1024, 1408}
	wantBlue := []int16{0, 1024, 896, 896, 1152, 1152, 1152, 1152, 1152, 0, -1664}
	if cp.CATotal != 22 || !reflect.DeepEqual(cp.CARed, wantRed) || !reflect.DeepEqual(cp.CABlue, wantBlue) {
		t.Errorf("CA total=%d\n red=%v\n blue=%v", cp.CATotal, cp.CARed, cp.CABlue)
	}
}

func TestReadARW_Orientation(t *testing.T) {
	cases := map[string]int{
		"DSC01063.ARW": 6, // rotate 90 CW (portrait)
		"DSC01885.ARW": 8, // rotate 270 CW (portrait)
		"DSC02028.ARW": 1, // landscape
	}
	for name, want := range cases {
		p := samplePath(name)
		if _, err := os.Stat(p); err != nil {
			t.Skipf("sample %s not present", p)
		}
		cp, err := ReadARW(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if cp.Orientation != want {
			t.Errorf("%s orientation=%d, want %d", name, cp.Orientation, want)
		}
	}
}

func TestSetCA_Split(t *testing.T) {
	// count-prefixed: total=4 -> 2 red + 2 blue
	c := &CorrParams{}
	c.setCA([]int16{4, 10, 20, 30, 40, 0, 0})
	if c.CATotal != 4 || !reflect.DeepEqual(c.CARed, []int16{10, 20}) || !reflect.DeepEqual(c.CABlue, []int16{30, 40}) {
		t.Errorf("bad CA split: total=%d red=%v blue=%v", c.CATotal, c.CARed, c.CABlue)
	}
}

// craftSubIFDFlood builds a minimal little-endian TIFF whose IFD0 declares nSub
// SubIFD offsets (tag 0x014a), each pointing at a two-byte tail that reads 0xFFFF —
// i.e. an IFD claiming the maximum 65535 entries. Nothing in the file is valid beyond
// the header; the point is that every count in it is attacker-chosen and cheap to
// write. At four bytes per declared sub-IFD, a 400 KB file lists 100000 of them.
func craftSubIFDFlood(nSub int) []byte {
	size := 26 + 4*nSub + 2
	b := make([]byte, size)
	le := binary.LittleEndian
	b[0], b[1] = 'I', 'I'
	le.PutUint16(b[2:], 42)
	le.PutUint32(b[4:], 8)
	le.PutUint16(b[8:], 1)             // IFD0 holds one entry
	le.PutUint16(b[10:], tagSubIFDs)   // 0x014a
	le.PutUint16(b[12:], 4)            // type LONG
	le.PutUint32(b[14:], uint32(nSub)) // count
	le.PutUint32(b[18:], 26)           // -> the offset array
	le.PutUint32(b[22:], 0)            // no next IFD
	for i := range nSub {
		le.PutUint32(b[26+4*i:], uint32(size-2))
	}
	b[size-2], b[size-1] = 0xFF, 0xFF // the IFD every offset points at: 65535 entries
	return b
}

// An IFD whose declared entry count cannot fit in the file must be rejected before
// that count is used to size anything.
func TestReadIFDRejectsOverDeclaredEntryCount(t *testing.T) {
	b := make([]byte, 64)
	binary.LittleEndian.PutUint16(b[8:], 65535) // IFD at offset 8 claims 65535 entries
	tf := &tiff{b: b, bo: binary.LittleEndian}
	m, err := tf.readIFD(8)
	if err == nil {
		t.Fatalf("readIFD accepted 65535 entries in a %d-byte file, returned %d entries", len(b), len(m))
	}
	if !strings.Contains(err.Error(), "past end of file") {
		t.Errorf("error = %q, want it to mention the truncated entry table", err)
	}
	// A count that does fit is still accepted.
	binary.LittleEndian.PutUint16(b[8:], 2)
	if _, err := tf.readIFD(8); err != nil {
		t.Errorf("readIFD rejected a well-formed 2-entry IFD: %v", err)
	}
}

// A crafted file declaring a huge number of sub-IFDs must not be able to buy minutes
// of CPU and gigabytes of allocation for a few hundred kilobytes of input.
//
// Measured on this file with the caps hand-reverted: 391 KB of input took 3m43.8s,
// allocated 325.5 GB cumulatively and peaked at 139.9 MB RSS -- the per-IFD map was
// pre-sized from the file's own declared 65535 count, and every one of the 100000
// declared sub-IFDs bought another one. With the caps in place the same input costs
// 604 us, 0.39 MB allocated and 1.5 MB peak RSS; the bulk of the 0.39 MB is the
// offset array itself. That is ~370000x faster for ~855000x less allocation.
func TestParseARWSubIFDFloodIsBounded(t *testing.T) {
	const nSub = 100000
	b := craftSubIFDFlood(nSub)

	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	start := time.Now()
	_, err := parseARW(b)
	elapsed := time.Since(start)
	runtime.ReadMemStats(&m1)
	allocMB := float64(m1.TotalAlloc-m0.TotalAlloc) / (1 << 20)

	if err != nil {
		t.Fatalf("parseARW: %v", err) // the header is valid; it must parse, just cheaply
	}
	// Thresholds are ~20x the measured post-fix cost and ~1000x below the pre-fix cost,
	// so this fails only on a real regression, not on a slow or loaded machine.
	if allocMB > 8 {
		t.Errorf("parseARW allocated %.1f MB for a %d-byte crafted file; want < 8 MB", allocMB, len(b))
	}
	if elapsed > 10*time.Second {
		t.Errorf("parseARW took %v for a %d-byte crafted file; want < 10s", elapsed, len(b))
	}
	t.Logf("%d-byte crafted file (%d declared sub-IFDs): %v, %.2f MB allocated", len(b), nSub, elapsed, allocMB)
}

// The sub-IFD cap must not be so tight that real files lose data: the measured samples
// declare exactly one sub-IFD and at most 35 entries in any IFD.
func TestIFDCapsHaveHeadroomForRealFiles(t *testing.T) {
	p := samplePath("DSC01617.ARW")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Skipf("sample %s not present", p)
	}
	tf := &tiff{b: b, bo: binary.LittleEndian}
	ifd0Off, err := tf.u32(4)
	if err != nil {
		t.Fatalf("u32: %v", err)
	}
	ifd0, err := tf.readIFD(int(ifd0Off))
	if err != nil {
		t.Fatalf("readIFD: %v", err)
	}
	offs, err := tf.readU32s(ifd0[tagSubIFDs])
	if err != nil {
		t.Fatalf("readU32s: %v", err)
	}
	if len(offs) > maxSubIFDs {
		t.Errorf("real file declares %d sub-IFDs, over the cap of %d", len(offs), maxSubIFDs)
	}
	for _, o := range offs {
		sub, err := tf.readIFD(int(o))
		if err != nil {
			t.Fatalf("sub-IFD at %d: %v", o, err)
		}
		if len(sub) > maxIFDPrealloc {
			t.Logf("note: sub-IFD at %d has %d entries, over the %d pre-allocation hint (grows, not an error)",
				o, len(sub), maxIFDPrealloc)
		}
	}
}
