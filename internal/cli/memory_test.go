package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
)

const (
	kib  = 1 << 10
	gibU = 1 << 30
)

// mem builds a memInfo for a machine with avail bytes free and cpus cores, under the stock-GC
// calibration. Tests that care about the tuned calibration say so explicitly.
func mem(avail uint64, cpus int) memInfo {
	return memInfo{avail: avail, availKnown: true, cpus: cpus, model: modelDefaultGC}
}

// TestModelsReproduceTheirMeasurements pins the two calibrations to the runs they were derived
// from. The coefficients are measured facts, not tuning knobs, and this is what stops someone
// "rounding" one of them without re-running the measurement: the affine model must land on the
// observed peaks it was fitted to.
//
// Peaks are wait4(2) ru_maxrss, in MiB, from `batch -o DIR` over four RX100M7 pairs.
func TestModelsReproduceTheirMeasurements(t *testing.T) {
	for _, tc := range []struct {
		name     string
		m        memModel
		measured map[int]float64 // jobs -> observed peak RSS, MiB
	}{
		{"stock GC", modelDefaultGC, map[int]float64{1: 2364.7, 2: 4538.8}},
		{"tuned GC", modelTunedGC, map[int]float64{1: 1397.7, 2: 2553.3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for jobs, want := range tc.measured {
				got := float64(tc.m.predictedPeak(jobs)) / (1 << 20)
				// 1 MiB: the constants are stored as whole MiB, so that is the whole of the
				// representation error. Anything larger means the fit was changed.
				if diff := got - want; diff > 1 || diff < -1 {
					t.Errorf("predictedPeak(%d) = %.1f MiB, measured %.1f MiB (off by %.1f)",
						jobs, got, want, diff)
				}
			}
		})
	}
	// The whole point of the tuned calibration: the marginal job is cheaper, which is what
	// lets a memory-bound machine run more of them.
	if modelTunedGC.perJob >= modelDefaultGC.perJob {
		t.Errorf("tuned per-job cost %d is not below stock %d; the GC tuning would be pointless",
			modelTunedGC.perJob, modelDefaultGC.perJob)
	}
}

func TestParseMemAvailable(t *testing.T) {
	const realProc = `MemTotal:        8216340 kB
MemFree:         6684956 kB
MemAvailable:    7457492 kB
Buffers:           47324 kB
`
	for _, tc := range []struct {
		name string
		in   string
		want uint64
		ok   bool
	}{
		{"real /proc/meminfo", realProc, 7457492 * kib, true},
		{"first line", "MemAvailable: 1024 kB\nMemTotal: 4 kB\n", 1024 * kib, true},
		{"no trailing newline", "MemTotal: 4 kB\nMemAvailable: 2048 kB", 2048 * kib, true},
		{"zero is a real answer", "MemAvailable:       0 kB\n", 0, true},
		// MemFree is not a substitute: it excludes reclaimable page cache and would put the
		// default at one job on a machine that can run four.
		{"MemFree alone is not enough", "MemTotal: 100 kB\nMemFree: 50 kB\n", 0, false},
		{"absent", "MemTotal: 8216340 kB\n", 0, false},
		{"empty", "", 0, false},
		{"no value", "MemAvailable:\n", 0, false},
		{"not a number", "MemAvailable: lots kB\n", 0, false},
		{"negative", "MemAvailable: -5 kB\n", 0, false},
		// An unexpected unit column is a format this code does not understand. Guessing at a
		// scale would silently size the pool against a number 1024x off.
		{"unknown unit", "MemAvailable: 12 MB\n", 0, false},
		// A near-miss key must not match: MemAvailableFoo is not MemAvailable.
		{"prefix collision", "MemAvailableFoo: 1 kB\n", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseMemAvailable(strings.NewReader(tc.in))
			if ok != tc.ok || got != tc.want {
				t.Errorf("parseMemAvailable = (%d, %v), want (%d, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestParseMemAvailableRejectsPrefixCollisionStrictly is separate because the "MemAvailableFoo"
// case above only proves the value is not returned; this proves the real key still wins when
// both are present, i.e. the scanner does not stop at the near-miss.
func TestParseMemAvailableRejectsPrefixCollisionStrictly(t *testing.T) {
	got, ok := parseMemAvailable(strings.NewReader("MemAvailableFoo: 1 kB\nMemAvailable: 4096 kB\n"))
	if !ok || got != 4096*kib {
		t.Errorf("parseMemAvailable = (%d, %v), want (%d, true)", got, ok, 4096*kib)
	}
}

// TestAvailableMemoryOnThisMachine is the one test that touches the real /proc. It asserts
// only what must hold anywhere, so it passes on a non-Linux builder (where it reports unknown)
// as well as here.
func TestAvailableMemoryOnThisMachine(t *testing.T) {
	got, ok := availableMemory()
	if _, err := os.Stat("/proc/meminfo"); err != nil {
		if ok {
			t.Errorf("availableMemory reported %d with no /proc/meminfo", got)
		}
		return
	}
	if !ok {
		t.Skip("/proc/meminfo present but unparseable on this machine")
	}
	if got == 0 || got > 1<<50 {
		t.Errorf("availableMemory = %d bytes, which is not a plausible MemAvailable", got)
	}
}

// TestAutoJobsDerivation is the table the review's finding turns on: what job count each
// machine gets by default. Expectations are written out rather than recomputed from the
// constants on purpose -- the constants are measurements, so changing one must force whoever
// changed it to look at what it does to every machine size, not just recompute silently.
func TestAutoJobsDerivation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		avail uint64
		cpus  int
		model memModel
		want  int
	}{
		// Memory-bound. 2 and 4 GiB cannot fit even one stock-GC job in their 80% budget, and
		// 1 is the floor: the tool still has to try.
		{"2 GiB, 4 cpus", 2 * gibU, 4, modelDefaultGC, 1},
		{"4 GiB, 4 cpus", 4 * gibU, 4, modelDefaultGC, 1},
		{"6 GiB, 4 cpus", 6 * gibU, 4, modelDefaultGC, 2},
		{"8 GiB, 4 cpus", 8 * gibU, 4, modelDefaultGC, 2},
		{"12 GiB, 8 cpus", 12 * gibU, 8, modelDefaultGC, 4},
		{"16 GiB, 8 cpus", 16 * gibU, 8, modelDefaultGC, 5},

		// CPU-bound: memory would allow more, cores would not, and a job above the core count
		// buys no throughput while still costing a full frame of RSS.
		{"8 GiB, 2 cpus", 8 * gibU, 2, modelDefaultGC, 2},
		{"16 GiB, 4 cpus", 16 * gibU, 4, modelDefaultGC, 4},
		{"32 GiB, 8 cpus", 32 * gibU, 8, modelDefaultGC, 8},
		{"64 GiB, 1 cpu", 64 * gibU, 1, modelDefaultGC, 1},

		// The tuned calibration buys real concurrency back on the same hardware: every one of
		// these is at least as large as its stock-GC twin above, several of them double.
		{"tuned 4 GiB, 4 cpus", 4 * gibU, 4, modelTunedGC, 2},
		{"tuned 8 GiB, 4 cpus", 8 * gibU, 4, modelTunedGC, 4},
		{"tuned 12 GiB, 8 cpus", 12 * gibU, 8, modelTunedGC, 8},
		{"tuned 16 GiB, 8 cpus", 16 * gibU, 8, modelTunedGC, 8},

		// Degenerate machines must still produce a runnable pool, never 0 or negative.
		{"no memory at all", 0, 8, modelDefaultGC, 1},
		{"one byte", 1, 8, modelDefaultGC, 1},
		{"cpus unreported", 8 * gibU, 0, modelDefaultGC, 2},
		{"cpus negative", 8 * gibU, -4, modelDefaultGC, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := memInfo{avail: tc.avail, availKnown: true, cpus: tc.cpus, model: tc.model}
			if got := autoJobs(m); got != tc.want {
				t.Errorf("autoJobs(%s avail, %d cpus) = %d, want %d",
					mib(tc.avail), tc.cpus, got, tc.want)
			}
		})
	}
}

// TestAutoJobsUnknownMemoryFallsBackToOne pins the non-Linux path. Guessing 2 -- which is what
// the old hardcoded default did on every machine -- is the specific thing being removed: an
// unmeasurable machine gets the smallest peak the tool can have, and says so.
func TestAutoJobsUnknownMemoryFallsBackToOne(t *testing.T) {
	for _, cpus := range []int{1, 2, 8, 64} {
		m := memInfo{availKnown: false, cpus: cpus, model: modelDefaultGC}
		if got := autoJobs(m); got != fallbackJobs {
			t.Errorf("autoJobs with unreadable memory and %d cpus = %d, want %d", cpus, got, fallbackJobs)
		}
	}
	// A stale avail must not leak through when availKnown is false.
	m := memInfo{avail: 512 * gibU, availKnown: false, cpus: 32, model: modelDefaultGC}
	if got := autoJobs(m); got != fallbackJobs {
		t.Errorf("autoJobs ignored availKnown=false and used avail: got %d, want %d", got, fallbackJobs)
	}
}

// TestAutoJobsNeverPlansPastTheBudget is the invariant the whole change exists to provide,
// swept rather than sampled: over every machine size from 256 MiB to 1 TiB and every plausible
// core count, the derived default's own predicted peak must fit the usable budget -- unless it
// is the floor of 1, which is not a choice.
func TestAutoJobsNeverPlansPastTheBudget(t *testing.T) {
	for _, model := range []memModel{modelDefaultGC, modelTunedGC} {
		for avail := uint64(256 << 20); avail <= 1<<40; avail += 256 << 20 {
			for _, cpus := range []int{1, 2, 4, 8, 16, 64, 256} {
				m := memInfo{avail: avail, availKnown: true, cpus: cpus, model: model}
				jobs := autoJobs(m)
				if jobs < 1 {
					t.Fatalf("autoJobs(%s, %d cpus) = %d; must be at least 1", mib(avail), cpus, jobs)
				}
				if jobs > cpus {
					t.Fatalf("autoJobs(%s, %d cpus) = %d; must not exceed the core count",
						mib(avail), cpus, jobs)
				}
				if jobs == 1 {
					continue // the floor: nothing smaller exists to choose
				}
				if peak := model.predictedPeak(jobs); peak > usableBytes(avail) {
					t.Fatalf("autoJobs(%s, %d cpus) = %d, whose predicted peak %s exceeds the %s budget",
						mib(avail), cpus, jobs, mib(peak), mib(usableBytes(avail)))
				}
			}
		}
	}
}

// TestDefaultNeverPicksTheReviewsOOMJobCount is the finding itself, as a test. The review
// measured `-j 4` OOM-killed on an 8 GB box (7478 MiB peak, "Out of memory: Killed process
// 1688 (arw2uhdr)"); the shipped default of 2 already needed 4701 MiB there. Re-measured on
// this tree the same run peaks at 7438.6 MiB and survives on an 8023 MiB machine -- which is
// the same finding, not a refutation of it: 92.7% of the box, with whether it lives decided by
// what else is resident. No amount of free memory on a machine that size may produce a default
// the model says will not fit.
func TestDefaultNeverPicksTheReviewsOOMJobCount(t *testing.T) {
	const total = 8 * gibU // the review's box
	for _, model := range []memModel{modelDefaultGC, modelTunedGC} {
		// Sweep every MemAvailable such a machine could report, including the unrealistic
		// "everything is free" end.
		for avail := uint64(128 << 20); avail <= total; avail += 128 << 20 {
			for _, cpus := range []int{2, 4, 8} {
				m := memInfo{avail: avail, availKnown: true, cpus: cpus, model: model}
				jobs := autoJobs(m)
				if peak := model.predictedPeak(jobs); jobs > 1 && peak > avail {
					t.Fatalf("on an 8 GiB box with %s available and %d cpus the default is -j %d, "+
						"predicted peak %s -- more than the machine has", mib(avail), cpus, jobs, mib(peak))
				}
			}
		}
	}
	// And concretely: the review's own machine, with essentially all of its 8 GiB free.
	if got := autoJobs(mem(7457492*kib, 2)); got != 2 {
		t.Errorf("the review's box (7.11 GiB available, 2 cpus) defaults to -j %d, want 2", got)
	}
	if got := autoJobs(mem(7457492*kib, 8)); got >= 4 {
		t.Errorf("8 cores on a 7.11 GiB-available box defaults to -j %d; the review measured -j 4 OOM-killed there", got)
	}
}

// TestJobMemoryWarningIsSilentWhenItFits: the derived default must never warn about itself,
// or the warning becomes noise that gets ignored on the run that matters.
func TestJobMemoryWarningIsSilentWhenItFits(t *testing.T) {
	for _, model := range []memModel{modelDefaultGC, modelTunedGC} {
		for avail := uint64(1 << 30); avail <= 128*gibU; avail += 512 << 20 {
			m := memInfo{avail: avail, availKnown: true, cpus: 8, model: model}
			jobs := autoJobs(m)
			if jobs == 1 {
				continue // may legitimately warn: the machine is too small for even one job
			}
			if msg := jobMemoryWarning(jobs, m); msg != "" {
				t.Fatalf("the derived default -j %d on a %s machine warns about itself: %s",
					jobs, mib(avail), msg)
			}
		}
	}
}

// TestJobMemoryWarningNamesTheNumbers checks the warning carries what the user needs to act on
// it: the requested count, the predicted peak, the measured per-job cost, the machine's
// available memory, and the count that would fit. A warning that just says "this may be too
// much" is the same dead end as no warning.
func TestJobMemoryWarningNamesTheNumbers(t *testing.T) {
	m := mem(4*gibU, 8) // 4 GiB free: -j 8 is hopeless
	msg := jobMemoryWarning(8, m)
	if msg == "" {
		t.Fatal("-j 8 on a 4 GiB machine produced no warning")
	}
	for _, want := range []string{
		"-j 8",                               // what was asked for
		mib(modelDefaultGC.predictedPeak(8)), // what it will cost
		mib(modelDefaultGC.perJob),           // the measured per-job figure
		mib(modelDefaultGC.base),             // the floor
		mib(4 * gibU),                        // what the machine has
		"measured",                           // that these are measurements, not guesses
		"OOM",                                // what will happen
		"-j 1 is what this machine supports",
		"Proceeding as asked", // and that the flag is still being honoured
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("warning does not mention %q:\n  %s", want, msg)
		}
	}
}

// TestJobMemoryWarningDistinguishesTightFromFatal: over the 80% budget but under the machine's
// actual memory is "you will have nothing left"; over the machine's memory is "you will be
// killed". Collapsing the two would either cry wolf or under-warn.
func TestJobMemoryWarningDistinguishesTightFromFatal(t *testing.T) {
	// 8 GiB free, -j 3: predicted 6.6 GiB. Over the 6.4 GiB budget, under the 8 GiB machine.
	tight := jobMemoryWarning(3, mem(8*gibU, 8))
	if tight == "" || strings.Contains(tight, "OOM") {
		t.Errorf("-j 3 with 8 GiB free should warn about headroom, not an OOM kill: %q", tight)
	}
	if !strings.Contains(tight, "nothing for anything else") {
		t.Errorf("-j 3 with 8 GiB free: %q", tight)
	}
	// 8 GiB free, -j 4: predicted 8.7 GiB, more than the machine has at all.
	fatal := jobMemoryWarning(4, mem(8*gibU, 8))
	if !strings.Contains(fatal, "OOM") {
		t.Errorf("-j 4 with 8 GiB free should predict an OOM kill: %q", fatal)
	}
	// 4 GiB free, -j 4: predicted 8.7 GiB, more than double what the machine has.
	if msg := jobMemoryWarning(4, mem(4*gibU, 8)); !strings.Contains(msg, "OOM") {
		t.Errorf("-j 4 with 4 GiB free should predict an OOM kill: %q", msg)
	}
}

// TestJobMemoryWarningUnknownMemory: with nothing to compare against, the fallback of 1 is
// silent, and anything above it says plainly that the check could not be made rather than
// implying it passed.
func TestJobMemoryWarningUnknownMemory(t *testing.T) {
	unknown := memInfo{availKnown: false, cpus: 8, model: modelDefaultGC}
	if msg := jobMemoryWarning(1, unknown); msg != "" {
		t.Errorf("-j 1 with unreadable memory warned: %q", msg)
	}
	msg := jobMemoryWarning(6, unknown)
	for _, want := range []string{"-j 6", "could not be read", "unchecked", mib(modelDefaultGC.perJob)} {
		if !strings.Contains(msg, want) {
			t.Errorf("warning for unreadable memory does not mention %q:\n  %s", want, msg)
		}
	}
	if strings.Contains(msg, "OOM") {
		t.Errorf("warning claims an OOM kill it cannot possibly predict: %q", msg)
	}
}

// TestWarnJobMemoryWritesToWarnOut checks the plumbing, and that a fitting count writes nothing
// at all rather than an empty line.
func TestWarnJobMemoryWritesToWarnOut(t *testing.T) {
	buf := captureWarnings(t)
	warnJobMemory(2, mem(64*gibU, 8))
	if buf.String() != "" {
		t.Errorf("a comfortable -j 2 printed %q", buf.String())
	}
	warnJobMemory(64, mem(4*gibU, 8))
	got := buf.String()
	if !strings.HasPrefix(got, "arw2uhdr: warning: ") || !strings.HasSuffix(got, "\n") {
		t.Errorf("warning is not a single prefixed line: %q", got)
	}
	if strings.Count(got, "\n") != 1 {
		t.Errorf("warning spans %d lines; it competes with per-file output: %q", strings.Count(got, "\n"), got)
	}
}

// TestJobsHelpQuotesTheMeasuredCost pins the docs-drift half of the finding. The old help said
// "~1.5 GB RAM at 20 MP" against a measured 2.35 GB -- a 56% understatement, and the reason
// -j 4 looked affordable. The help must quote the model's own number, whichever calibration
// is active, so the two cannot drift apart again.
func TestJobsHelpQuotesTheMeasuredCost(t *testing.T) {
	for _, m := range []memModel{modelDefaultGC, modelTunedGC} {
		help := jobsHelp(memInfo{model: m})
		if !strings.Contains(help, mib(m.perJob)) {
			t.Errorf("-j help does not quote the measured per-job cost %s: %q", mib(m.perJob), help)
		}
		if strings.Contains(help, "1.5 GB") {
			t.Errorf("-j help still quotes the stale 1.5 GB figure: %q", help)
		}
		// The policy has to be discoverable from the help, since it is what the user hits.
		for _, want := range []string{"MemAvailable", "NumCPU", "warned about, not refused"} {
			if !strings.Contains(help, want) {
				t.Errorf("-j help does not state %q: %q", want, help)
			}
		}
	}
}

// TestBatchJobsDefaultIsDerived is the flag-level assertion: -j's default has to come out of
// autoJobs, not a constant. Registering on a throwaway FlagSet with a synthetic machine is
// what makes this checkable without a real conversion.
func TestBatchJobsDefaultIsDerived(t *testing.T) {
	for _, tc := range []struct {
		mem  memInfo
		want int
	}{
		{mem(64*gibU, 8), 8},
		{mem(8*gibU, 4), 2},
		{mem(2*gibU, 8), 1},
		{memInfo{availKnown: false, cpus: 16, model: modelDefaultGC}, fallbackJobs},
	} {
		fs := flag.NewFlagSet("batch", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var bf batchFlags
		bf.register(fs, tc.mem)
		if got := fs.Lookup("j").DefValue; got != strconv.Itoa(tc.want) {
			t.Errorf("-j default for %s/%d cpus = %s, want %d", mib(tc.mem.avail), tc.mem.cpus, got, tc.want)
		}
		// And the value the flag resolves to when the user says nothing.
		if err := fs.Parse(nil); err != nil {
			t.Fatal(err)
		}
		if bf.jobs != tc.want {
			t.Errorf("unparsed -j = %d, want %d", bf.jobs, tc.want)
		}
	}
	// The old default was the constant 2 regardless of the machine. Two very different
	// machines must not agree, or nothing was actually derived.
	small, big := flag.NewFlagSet("s", flag.ContinueOnError), flag.NewFlagSet("b", flag.ContinueOnError)
	var bs, bb batchFlags
	bs.register(small, mem(2*gibU, 8))
	bb.register(big, mem(64*gibU, 8))
	if small.Lookup("j").DefValue == big.Lookup("j").DefValue {
		t.Errorf("a 2 GiB and a 64 GiB machine both default to -j %s; the default is still a constant",
			small.Lookup("j").DefValue)
	}
}

// unconvertablePairs creates n ARW+JPEG pairs that discoverPairs will find and Convert will
// reject immediately. That is what makes the batch-level tests here cost milliseconds instead
// of gigabytes: the pool, the warning and the tally all run for real, but no frame is ever
// decoded.
func unconvertablePairs(t *testing.T, n int) string {
	t.Helper()
	dir := t.TempDir()
	for i := range n {
		for _, ext := range []string{".ARW", ".JPG"} {
			p := filepath.Join(dir, fmt.Sprintf("DSC%04d%s", i, ext))
			if err := os.WriteFile(p, []byte("not an image"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

// TestBatchExplicitJobsAreHonouredNotCapped is the back-pressure policy decision, pinned.
// -j 1024 cannot fit on any machine this will ever run on (its predicted peak is ~1.1 TiB), so
// it must warn -- and it must still proceed, because silently substituting a different number
// for the one the user typed is the failure mode this package keeps removing.
//
// The directory holds maxJobs pairs so that the requested count is genuinely the pool width;
// with fewer pairs the effective count would be the pair count and the warning would rightly
// be about that instead (see TestBatchPoolIsNeverWiderThanTheWork).
func TestBatchExplicitJobsAreHonouredNotCapped(t *testing.T) {
	dir := unconvertablePairs(t, maxJobs)
	buf := captureWarnings(t)

	// Every pair fails to decode, so runBatch reports a failure exit; the assertion here is
	// about the warning, not the conversions.
	_ = runBatch([]string{"-j", strconv.Itoa(maxJobs), "-o", t.TempDir(), dir})

	got := buf.String()
	if !strings.Contains(got, fmt.Sprintf("-j %d", maxJobs)) {
		t.Errorf("no warning naming the requested job count: %q", got)
	}
	for _, want := range []string{"Proceeding as asked", "measured"} {
		if !strings.Contains(got, want) {
			t.Errorf("warning does not contain %q: %q", want, got)
		}
	}
}

// TestBatchPoolIsNeverWiderThanTheWork: -j is a ceiling on concurrency, and concurrency is
// also bounded by how many pairs exist. Sizing the pool and the memory warning from the raw
// flag made `-j 8` over a single pair predict a 9.3 GiB peak and announce a likely OOM kill,
// for a run that peaked at roughly one job's worth. The warning is this tool's entire
// back-pressure mechanism; one that fires on runs that were never at risk is one that gets
// ignored on the run that is.
func TestBatchPoolIsNeverWiderThanTheWork(t *testing.T) {
	dir := unconvertablePairs(t, 1)
	buf := captureWarnings(t)
	_ = runBatch([]string{"-j", strconv.Itoa(maxJobs), "-o", t.TempDir(), dir})

	if got := buf.String(); strings.Contains(got, "OOM") {
		t.Errorf("a one-pair run warned about an OOM kill it could not have caused: %q", got)
	}
}

// TestBatchNoPairsDoesNotWarnAboutMemory: a run with nothing to convert asks for no memory, so
// it has nothing to warn about, however large a -j it was handed.
func TestBatchNoPairsDoesNotWarnAboutMemory(t *testing.T) {
	buf := captureWarnings(t)
	if err := runBatch([]string{"-j", strconv.Itoa(maxJobs), t.TempDir()}); err != nil {
		t.Fatalf("an empty batch returned %v, want nil", err)
	}
	if got := buf.String(); got != "" {
		t.Errorf("a batch that found no pairs warned about memory: %q", got)
	}
}

// TestBatchOutOfRangeJobsStillRejected guards the typo cap. It is a different mechanism from
// the memory warning and must survive it: -j 0 and -j -4 used to become a silent 1.
func TestBatchOutOfRangeJobsStillRejected(t *testing.T) {
	dir := t.TempDir()
	for _, j := range []string{"0", "-4", strconv.Itoa(maxJobs + 1), "999999"} {
		err := runBatch([]string{"-j", j, dir})
		var ee *ExitError
		if !errors.As(err, &ee) || ee.Code != ExitUsage {
			t.Errorf("batch -j %s returned %v, want a usage ExitError", j, err)
			continue
		}
		if !strings.Contains(ee.Message, "out of range") {
			t.Errorf("batch -j %s message = %q, want it to say out of range", j, ee.Message)
		}
	}
}

// TestGCTuningStandsDownForUserEnv: GOGC and GOMEMLIMIT are how a user says they are managing
// this process's memory themselves. debug.SetGCPercent would silently overrule GOGC, which is
// precisely the kind of quiet override the rest of this package exists to remove.
func TestGCTuningStandsDownForUserEnv(t *testing.T) {
	for _, tc := range []struct {
		name, key, val string
		want           bool
	}{
		{"nothing set", "", "", true},
		{"GOGC set", "GOGC", "200", false},
		{"GOGC off", "GOGC", "off", false},
		{"GOMEMLIMIT set", "GOMEMLIMIT", "4GiB", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GOGC", "")
			t.Setenv("GOMEMLIMIT", "")
			if tc.key != "" {
				t.Setenv(tc.key, tc.val)
			}
			if got := gcTuningApplies(); got != tc.want {
				t.Errorf("gcTuningApplies() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestTuneGCForBatchSetsAndRestores checks the policy is actually installed, and actually put
// back: batch is the whole process today, but a global left changed is how a later command --
// or the next test -- starts silently running under someone else's GC.
func TestTuneGCForBatchSetsAndRestores(t *testing.T) {
	t.Setenv("GOGC", "")
	t.Setenv("GOMEMLIMIT", "")

	before := debug.SetGCPercent(100) // read and pin a known starting point
	t.Cleanup(func() { debug.SetGCPercent(before) })

	restore := tuneGCForBatch()
	during := debug.SetGCPercent(batchGCPercent) // returns the value tuneGCForBatch installed
	if during != batchGCPercent {
		t.Errorf("during batch GOGC = %d, want %d", during, batchGCPercent)
	}
	restore()
	if after := debug.SetGCPercent(100); after != 100 {
		t.Errorf("after restore GOGC = %d, want the original 100", after)
	}
}

// TestTuneGCForBatchIsANoOpWhenUserSetGOGC pairs with the stand-down check above: it must not
// merely decline to lower the target, it must not touch it at all.
func TestTuneGCForBatchIsANoOpWhenUserSetGOGC(t *testing.T) {
	t.Setenv("GOGC", "250")
	t.Setenv("GOMEMLIMIT", "")

	before := debug.SetGCPercent(250)
	t.Cleanup(func() { debug.SetGCPercent(before) })

	restore := tuneGCForBatch()
	defer restore()
	if during := debug.SetGCPercent(250); during != 250 {
		t.Errorf("tuneGCForBatch overrode the user's GOGC: percent is %d, want 250", during)
	}
}

// TestReadMemInfoPicksTheCalibrationThatWillApply: the model used to size the pool has to be
// the one describing the run that is about to happen, or the default is derived from a GC
// policy the process is not using.
func TestReadMemInfoPicksTheCalibrationThatWillApply(t *testing.T) {
	t.Setenv("GOGC", "")
	t.Setenv("GOMEMLIMIT", "")
	if got := readMemInfo(); !got.model.tuned {
		t.Errorf("with no GC env set, readMemInfo chose the stock calibration; batch will tune, so it must not")
	}
	t.Setenv("GOGC", "100")
	if got := readMemInfo(); got.model.tuned {
		t.Errorf("with GOGC set, readMemInfo chose the tuned calibration; batch will stand down, so it must not")
	}
	if got := readMemInfo(); got.cpus < 1 {
		t.Errorf("readMemInfo reported %d cpus", got.cpus)
	}
}

func TestMibRendering(t *testing.T) {
	for _, tc := range []struct {
		in   uint64
		want string
	}{
		{0, "0 MiB"},
		{512 << 20, "512 MiB"},
		{1 << 30, "1.0 GiB"},
		{2174 << 20, "2.1 GiB"},
		{uint64(7457492) * kib, "7.1 GiB"},
	} {
		if got := mib(tc.in); got != tc.want {
			t.Errorf("mib(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
