package cli

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
)

// Memory budgeting for the batch worker pool.
//
// A batch job holds a whole 20 MP frame in several representations at once, so `-j N`
// multiplies peak RSS by very nearly N. The shipped default used to be the constant 2 with
// flag help quoting "~1.5 GB RAM at 20 MP", and nothing anywhere compared either number to
// the memory the machine actually had. On an 8 GB box that made `-j 4` -- a value the docs
// invited -- a reliable `Out of memory: Killed process (arw2uhdr)`.
//
// Two mechanisms replace that constant, and they are independent:
//
//  1. The job count is derived from MemAvailable and NumCPU through the affine model in
//     memModel, whose coefficients are measured (see modelDefaultGC).
//  2. The GC's heap growth target is lowered for the duration of a batch, which cuts peak
//     RSS by 28% for no measurable CPU (see tuneGCForBatch).
//
// The second changes the first: a tuned run has a genuinely smaller per-job cost, so the
// model comes in two calibrations and readMemInfo picks whichever one the run will use.
//
// # Measurement method
//
// Every number below is wait4(2)'s ru_maxrss for the whole arw2uhdr process -- the kernel's
// own high-water mark of resident set size, the same value /proc/<pid>/status reports as
// VmHWM. The kernel maintains it as RSS grows rather than sampling it, so it cannot miss a
// spike; its resolution is one page. Each run converted the same four RX100M7 pairs
// (5472x3648, 20.0 MP) with -o pointing at a scratch directory.
//
//	          peak RSS      CPU (user+sys)
//	-j 1      2453.0 MiB    88.2 s
//	-j 2      4332.8 MiB    89.0 s
//	-j 1 tuned 1911.8 MiB   89.3 s
//	-j 2 tuned 3114.9 MiB   87.8 s

// memModel is peak RSS as an affine function of the job count: base + jobs*perJob. Two
// calibrations exist because the GC policy moves both coefficients, and using the wrong one
// would either under-predict (and OOM) or over-predict (and leave cores idle).
type memModel struct {
	// perJob is the marginal peak RSS of one more concurrent job, per 20 MP frame. It scales
	// with pixel count: a 12 MP body costs roughly 60% of it, a 60 MP one roughly triple.
	// That is the main reason an explicit -j is warned about rather than refused.
	perJob uint64
	// base is the job-count-independent floor: the binary, the Go runtime, LibRaw's static
	// tables, and the one-off allocations a run makes whether it converts one pair or two
	// hundred.
	base uint64
	// tuned records which calibration this is, for the warning text.
	tuned bool
}

var (
	// modelDefaultGC calibrates against the stock GC (GOGC=100), which is what runs when the
	// user has set GOGC or GOMEMLIMIT themselves and tuneGCForBatch stands down.
	//   perJob = peak(2) - peak(1)   = 4332.8 - 2453.0 = 1879.8 MiB
	//   base   = 2*peak(1) - peak(2) = 4906.0 - 4332.8 =  573.2 MiB
	modelDefaultGC = memModel{perJob: 1880 << 20, base: 573 << 20}

	// modelTunedGC calibrates against batchGCPercent, the policy tuneGCForBatch installs.
	//   perJob = 3114.9 - 1911.8 = 1203.1 MiB
	//   base   = 2*1911.8 - 3114.9 = 708.7 MiB
	// The floor rises (a tighter heap target keeps less slack, so more of the floor is live
	// rather than reclaimable) while the per-job cost falls by 36%. The second dominates from
	// two jobs upward, which is the whole point.
	modelTunedGC = memModel{perJob: 1203 << 20, base: 709 << 20, tuned: true}
)

const (
	// batchGCPercent is the heap growth target tuneGCForBatch installs, down from the stock
	// 100. See tuneGCForBatch for the measurements that chose it.
	batchGCPercent = 40

	// usableNum/usableDen is the fraction of MemAvailable the default is allowed to plan
	// against. MemAvailable is the kernel's *estimate* of what can be handed out without
	// swapping, it moves while the batch runs, and the user generally has a browser they
	// would like to keep. Planning to consume all of it is how a "safe" default still gets
	// OOM-killed, so the default aims at 80% of it.
	usableNum, usableDen = 4, 5

	// fallbackJobs is the default when memory cannot be read at all (non-Linux, or /proc not
	// mounted). One job is the only count that is safe without knowing anything about the
	// machine: it is the smallest peak the tool can have, and a user with memory to spare
	// only has to pass -j to say so. Guessing 2 here is what the old constant did.
	fallbackJobs = 1
)

// memInfo is what a job-count decision is made against. Keeping it a plain struct is what
// makes the derivation a pure function of (memory, CPUs, model) and therefore testable
// without allocating gigabytes or depending on the machine the test runs on.
type memInfo struct {
	// avail is MemAvailable in bytes. Meaningless unless availKnown.
	avail      uint64
	availKnown bool
	// cpus is runtime.NumCPU().
	cpus int
	// model is the calibration that applies to this run.
	model memModel
}

// readMemInfo samples the current machine and picks the calibration that will apply.
func readMemInfo() memInfo {
	avail, ok := availableMemory()
	m := memInfo{avail: avail, availKnown: ok, cpus: runtime.NumCPU(), model: modelDefaultGC}
	if gcTuningApplies() {
		m.model = modelTunedGC
	}
	return m
}

// availableMemory reports MemAvailable from /proc/meminfo, in bytes.
//
// MemAvailable rather than MemFree: MemFree excludes the page cache, most of which is
// reclaimable, so it understates by gigabytes on any machine that has been up for a while
// and would push the default to one job on a box that can comfortably run four.
//
// There is no portable way to ask this question and adding a dependency for it is not worth
// it, so everything other than Linux/proc reports "unknown" and the caller falls back to
// fallbackJobs while saying out loud that it is guessing. That is deliberate: silently
// treating "I could not measure" as "there is plenty" is the failure mode being fixed here.
func availableMemory() (uint64, bool) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	defer func() { _ = f.Close() }()
	return parseMemAvailable(f)
}

// parseMemAvailable pulls MemAvailable out of a /proc/meminfo stream. Split from the open so
// the parse can be tested on a fixture rather than on whatever the test machine happens to
// have free.
func parseMemAvailable(r io.Reader) (uint64, bool) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		// "MemAvailable:   7457492 kB"
		rest, ok := strings.CutPrefix(sc.Text(), "MemAvailable:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return 0, false
		}
		kib, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return 0, false
		}
		// The unit column says "kB" but the kernel means KiB (Documentation/filesystems/proc.rst).
		// Anything else is a format this code does not understand; do not guess at a scale.
		if len(fields) > 1 && fields[1] != "kB" {
			return 0, false
		}
		return kib << 10, true
	}
	return 0, false
}

// predictedPeak is the model: peak RSS is affine in the job count.
func (m memModel) predictedPeak(jobs int) uint64 {
	if jobs < 1 {
		jobs = 1
	}
	return m.base + uint64(jobs)*m.perJob
}

// usableBytes is how much of avail the tool is willing to plan against.
func usableBytes(avail uint64) uint64 { return avail / usableDen * usableNum }

// affordableJobs is the largest job count whose predicted peak fits the usable share of avail.
// It floors at 1: there is no such thing as half a job, and a machine too small for one job
// still has to try (with a warning) rather than refuse to run at all.
func (m memModel) affordableJobs(avail uint64) int {
	budget := usableBytes(avail)
	if budget <= m.base {
		return 1
	}
	n := (budget - m.base) / m.perJob
	if n < 1 {
		return 1
	}
	// Cap the arithmetic before it meets an int: a machine reporting a nonsense MemAvailable
	// must not produce a pool of two billion goroutines.
	if n > uint64(maxJobs) {
		return maxJobs
	}
	return int(n)
}

// autoJobs derives the default -j from memory and CPU count.
//
// Two ceilings, both real:
//   - memory, via affordableJobs. This is the one the review's finding is about.
//   - runtime.NumCPU(). The pipeline is CPU-bound (RAW develop, registration, resample), so a
//     job count above the core count buys no throughput at all and still costs a full frame
//     of RSS each. Spending 1.2 GiB for nothing is strictly worse than not spending it.
//
// The result is never 0 and never negative, which is what the old max(jobs, 1) was papering
// over on the flag side.
func autoJobs(m memInfo) int {
	if !m.availKnown {
		return fallbackJobs
	}
	n := m.model.affordableJobs(m.avail)
	if m.cpus >= 1 && n > m.cpus {
		n = m.cpus
	}
	if n < 1 {
		n = 1
	}
	return n
}

// jobMemoryWarning returns the warning to print for a chosen job count, or "" when the count
// fits. It is the pure half of warnJobMemory so it can be asserted on in tests.
//
// The policy is warn-and-proceed, not a hard cap, and the choice is deliberate:
//
//   - The per-job figure is measured on 20 MP frames. A user shooting 12 MP pays about 60% of
//     it, so a hard cap would refuse a job count their machine genuinely can run, with no way
//     to say otherwise. Being wrong in the direction of "you may not" is worse than being
//     wrong in the direction of "here is what I measured, your call".
//   - MemAvailable is an estimate, it moves, and it does not know about swap, zram, or the
//     browser the user is about to close.
//   - Silently ignoring an explicit flag is the failure mode this package spent its last
//     several fixes removing (see the -j 0, -skip-existing and no-op-flag comments).
//     Honouring the flag and saying what it will cost keeps the user in charge.
//
// What is not negotiable is that the cost is stated before the run starts, in the units
// needed to check it: the measured per-job figure, the machine's available memory, and the
// job count that does fit.
func jobMemoryWarning(jobs int, m memInfo) string {
	if !m.availKnown {
		// Nothing to compare against. Only worth a word if the user is asking for more
		// concurrency than the blind fallback would have chosen.
		if jobs <= fallbackJobs {
			return ""
		}
		return fmt.Sprintf("-j %d: this machine's available memory could not be read "+
			"(no readable /proc/meminfo), so the ~%s per job this needs at 20 MP is unchecked",
			jobs, mib(m.model.perJob))
	}
	want := m.model.predictedPeak(jobs)
	if want <= usableBytes(m.avail) {
		return ""
	}
	msg := fmt.Sprintf("-j %d needs about %s at peak (measured: %s per job at 20 MP plus a %s floor) "+
		"but only %s is available on this machine",
		jobs, mib(want), mib(m.model.perJob), mib(m.model.base), mib(m.avail))
	if want > m.avail {
		msg += "; the run will very likely be killed by the OOM killer"
	} else {
		msg += "; that leaves nothing for anything else you are running"
	}
	return msg + fmt.Sprintf(". -j %d is what this machine supports. Proceeding as asked", autoJobs(m))
}

// warnJobMemory prints the warning for a chosen job count, if there is one.
func warnJobMemory(jobs int, m memInfo) {
	if msg := jobMemoryWarning(jobs, m); msg != "" {
		_, _ = fmt.Fprintf(warnOut, "arw2uhdr: warning: %s\n", msg)
	}
}

// gcTuningApplies reports whether batch may install its own GC policy.
//
// It stands down when the user has set either GOGC or GOMEMLIMIT, including GOGC=off. Those
// variables are how a user says "I am managing this process's memory myself" -- on a build
// box with a cgroup limit, say -- and debug.SetGCPercent would silently overrule GOGC, which
// is exactly the class of bug the rest of this package has been removing.
func gcTuningApplies() bool {
	return os.Getenv("GOGC") == "" && os.Getenv("GOMEMLIMIT") == ""
}

// tuneGCForBatch lowers the GC's heap growth target for the duration of a batch run.
//
// Measured on the four-pair batch, peak RSS from ru_maxrss and cost as CPU seconds
// (user+sys, because wall time on a shared box measures the other tenants):
//
//	                        peak RSS    vs stock    CPU      vs stock
//	stock (GOGC=100) -j 2   4332.8 MiB       --     89.0 s       --
//	GOGC=40 -j 2            3114.9 MiB    -28.1%    87.8 s     -1.4%
//	GOMEMLIMIT=2600MiB -j 2 3198.6 MiB    -26.2%    92.1 s     +3.4%
//	GOMEMLIMIT=3400MiB -j 2 3907.6 MiB     -9.8%    93.0 s     +4.4%
//
// So the review's "modest throughput cost" for GOGC=40 measures, on this tree, as no cost at
// all: 1.4% the wrong way is inside the run-to-run spread (87.8-93.0 s across six runs). The
// pipeline's CPU is LibRaw's decode and float32 pixel maths, neither of which is GC work, so
// collecting more often mostly costs cache traffic the workload was already paying.
//
// SetMemoryLimit was the expected answer -- a soft ceiling is a better-shaped tool than a
// blunt collection-frequency change -- and it measured worse on both axes. The reason is
// specific to this program and worth writing down: the RAW develop is cgo (LibRaw mallocs its
// own buffers), and SetMemoryLimit governs only the Go runtime's memory. The two runs above
// overshot their limits by 598 MiB and 508 MiB respectively -- consistently ~0.5 GiB of RSS
// the limit cannot see -- so it would have to be set half a gigabyte below the RSS actually
// wanted, guessed rather than derived, and it still costs 3-4% CPU forcing collections near
// the limit. A limit that cannot observe a third of the thing it is limiting is the wrong
// instrument here, so this uses SetGCPercent and the model is calibrated to it.
//
// The restore function puts the previous value back; batch is the whole process, but leaving
// a global changed behind is how tests start affecting each other.
func tuneGCForBatch() (restore func()) {
	if !gcTuningApplies() {
		return func() {}
	}
	prev := debug.SetGCPercent(batchGCPercent)
	return func() { debug.SetGCPercent(prev) }
}

// jobsHelp is the -j flag's help text.
//
// It is built rather than written out because the per-job figure in it is the one number the
// review caught drifting: the flag said "~1.5 GB RAM at 20 MP" while the measured cost was
// ~2.35 GB, a 56% understatement, which is exactly what made -j 4 sound reasonable. Deriving
// the string from the active model means the help cannot disagree with the model again --
// there is one place to change, and TestJobsHelpQuotesTheMeasuredCost pins that it is quoted.
func jobsHelp(m memInfo) string {
	return fmt.Sprintf("parallel jobs (default: derived from MemAvailable and NumCPU). "+
		"Each job peaks at ~%s of RSS at 20 MP; a larger -j is honoured but warned about, not refused",
		mib(m.model.perJob))
}

// mib renders a byte count the way the warning needs to be read: one decimal place in GiB, so
// "1.2 GiB" and "0.7 GiB" are comparable at a glance, and never in bytes.
func mib(b uint64) string {
	const gib = 1 << 30
	if b >= gib {
		return fmt.Sprintf("%.1f GiB", float64(b)/gib)
	}
	return fmt.Sprintf("%.0f MiB", float64(b)/(1<<20))
}
