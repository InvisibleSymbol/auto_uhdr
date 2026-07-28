package cli

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/invis/arw2uhdr"
)

// batchFlags holds the batch-only knobs. It exists as a named type for the same reason
// convertFlags does: so a test can register the flags on its own FlagSet and read back what
// the defaults resolved to, without going through runBatch and a real conversion. That is the
// only way to assert that -j's default is *derived* rather than a constant, which is the
// property the review's finding turns on.
type batchFlags struct {
	conv   convertFlags
	jobs   int
	outDir string
	skip   bool
}

func (b *batchFlags) register(fs *flag.FlagSet, mem memInfo) {
	b.conv.register(fs)
	fs.IntVar(&b.jobs, "j", autoJobs(mem), jobsHelp(mem))
	fs.StringVar(&b.outDir, "o", "", "output directory (default: next to each JPEG)")
	fs.BoolVar(&b.skip, "skip-existing", false, "skip pairs whose output already exists")
}

// runBatch implements `arw2uhdr batch`: convert every paired ARW found under the
// given directories/files, with a bounded worker pool. Failures are logged, not
// fatal; a summary is printed and a non-zero code returned if any pair failed.
func runBatch(args []string) error {
	fs := flag.NewFlagSet("batch", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	// Sampled once and used for the default, the warning and the GC ceiling alike, so the
	// number the help advertises and the number the warning checks against cannot come from
	// two different moments of the machine's life.
	mem := readMemInfo()
	var bf batchFlags
	bf.register(fs, mem)
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: arw2uhdr batch [flags] <dir|file>...\n\nflags:\n")
		fs.PrintDefaults()
	}
	if stop, err := parseFlags(fs, args); stop {
		return err
	}
	roots := fs.Args()
	if len(roots) == 0 {
		return usageErr("batch: missing <dir|file>...")
	}
	// The pool size used to be max(bf.jobs, 1), which turned -j 0 and -j -4 into a silent 1.
	if bf.jobs < 1 || bf.jobs > maxJobs {
		return usageErr("-j %d out of range: must be in [1, %d]", bf.jobs, maxJobs)
	}
	opts, err := bf.conv.options()
	if err != nil {
		return err
	}

	pairs, err := discoverPairs(roots, bf.outDir)
	if err != nil {
		return inputErr("%v", err)
	}
	if len(pairs) == 0 {
		fmt.Println("batch: no ARW+JPEG pairs found")
		return nil
	}
	if bf.outDir != "" {
		if err := os.MkdirAll(bf.outDir, 0o755); err != nil {
			return &ExitError{Code: ExitWrite, Message: err.Error()}
		}
	}
	// A pool can never be wider than the work there is to do. -j 8 over three pairs starts
	// three conversions and peaks at three jobs' worth of memory, so sizing and warning on the
	// raw flag reported "8 job(s)" for a run that could only ever start three, and -- because
	// the warning compares a predicted peak against MemAvailable -- announced a likely OOM kill
	// for memory the run was never going to ask for. Measured on this box: `-j 8` over a
	// directory holding one pair predicted 9.3 GiB and warned, while the run actually peaked at
	// roughly one job's 1.4 GiB. A warning that cries wolf is one that gets ignored on the run
	// that matters, and that warning is the whole of this tool's back-pressure.
	//
	// This is not the silent clamping of an explicit flag that jobMemoryWarning refuses to do:
	// -j is honoured exactly as a ceiling on concurrency. There is simply no fourth pair for a
	// fourth job to convert.
	jobs := min(bf.jobs, len(pairs))

	// After the walk, so the count above is the real one, but before a single conversion, so
	// the cost is on screen while there is still time to Ctrl-C it rather than after 40 minutes
	// of a 200-image run. Silent when the count fits, which for the derived default is every
	// time. A run that found no pairs returned above and never reaches this: there is no memory
	// question to answer about work that does not exist.
	warnJobMemory(jobs, mem)
	fmt.Printf("batch: %d pair(s), %d job(s)\n", len(pairs), jobs)

	// Only now, with work about to start: the GC policy is for the conversions, and the
	// flag-parsing and directory-walking above have no heap to speak of. Restored on the way
	// out so nothing observes a process-global left changed.
	defer tuneGCForBatch()()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	tally := runBatchPairs(ctx, arw2uhdr.New(opts), pairs, jobs, bf.skip)
	fmt.Printf("batch: done (%s)\n", tally.summary())
	warnBatchCompat(tally.sample)
	return tally.exit()
}

// warnBatchCompat prints the gain-map compatibility warning once for the whole run.
//
// Once, not once per pair: every pair in a batch is converted with the same Options, so the
// answer is the same for all of them, and repeating a five-line warning 200 times would bury
// the per-file failures it sits next to. The file it inspects is the tally's sample.
func warnBatchCompat(sample string) {
	if sample == "" {
		return // nothing converted, so there is no output to judge
	}
	c, err := compatOf(sample)
	if err != nil {
		warnCompatUnreadable(sample, err)
		return
	}
	warnCompat(c)
}

// pairConverter is the slice of *arw2uhdr.Converter that the batch worker pool actually uses.
// Naming it lets the tests drive the pool with a fake instead of a 20 MP RAW decode, which is
// why batch.go had no tests at all.
type pairConverter interface {
	Convert(ctx context.Context, in arw2uhdr.Input) (*arw2uhdr.Result, error)
}

// batchTally records the fate of every discovered pair. The four buckets always sum to the
// number of pairs, which is the invariant the old "len(pairs) - nFail" arithmetic broke.
type batchTally struct {
	ok        int // converted and written
	failed    int // conv.Convert returned an error
	skipped   int // -skip-existing found the output already there
	abandoned int // never started: the context was cancelled before we got to it
	code      ExitCode

	// sample is one successfully written output, used for the run's single gain-map
	// compatibility check. It is the lowest path rather than whichever worker finished
	// first, so a batch reports the same thing on every run.
	sample string
}

// runBatchPairs converts pairs with a bounded worker pool and tallies the outcomes.
func runBatchPairs(ctx context.Context, conv pairConverter, pairs []arw2uhdr.Input, jobs int, skip bool) batchTally {
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		t       batchTally
		skipped int // main goroutine only, so it needs no lock
		sem     = make(chan struct{}, jobs)
	)
	for _, in := range pairs {
		if ctx.Err() != nil {
			break
		}
		if skip {
			if _, err := os.Stat(in.Output); err == nil {
				fmt.Printf("SKIP  %s\n", filepath.Base(in.Output))
				skipped++
				continue
			}
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(in arw2uhdr.Input) {
			defer wg.Done()
			defer func() { <-sem }()
			res, err := conv.Convert(ctx, in)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.failed++
				t.note(convertExit(err).Code)
				fmt.Fprintf(os.Stderr, "FAIL  %s: %v\n", filepath.Base(in.ARW), err)
				return
			}
			t.ok++
			if t.sample == "" || res.Output < t.sample {
				t.sample = res.Output
			}
			fmt.Printf("OK    %s -> %s (%.1fs)\n", filepath.Base(in.ARW), filepath.Base(res.Output), float64(res.ElapsedMs)/1000)
		}(in)
	}
	wg.Wait()

	t.skipped = skipped
	// Whatever is left never ran: the loop broke out on a cancelled context.
	t.abandoned = len(pairs) - t.ok - t.failed - t.skipped
	return t
}

// note folds one failure's exit code into the tally, keeping the earliest failing stage -- the
// first thing worth fixing -- so that, unlike "whichever worker finished first", the result does
// not depend on how the pool happened to schedule. A batch of 200 files reports the same code on
// every run.
//
// It compares [stageRank] rather than the codes themselves. The two agreed while the pipeline had
// six failure points and the codes ascended with them; ExitRegister (9) and ExitBaseFix (10) run between
// lens and render but could not take values in that range without breaking the published contract,
// so numeric order would now report a write failure as earlier than a registration failure.
func (t *batchTally) note(code ExitCode) {
	if t.code == ExitOK || stageRank(code) < stageRank(t.code) {
		t.code = code
	}
}

// summary renders the counts, mentioning the skipped and abandoned buckets only when they are
// non-empty so the ordinary line stays short.
func (t batchTally) summary() string {
	s := fmt.Sprintf("%d ok, %d failed", t.ok, t.failed)
	if t.skipped > 0 {
		s += fmt.Sprintf(", %d skipped", t.skipped)
	}
	if t.abandoned > 0 {
		s += fmt.Sprintf(", %d not started: interrupted", t.abandoned)
	}
	return s
}

// exit maps the tally to the process exit status.
//
// Anything that did not convert is a non-zero exit: reporting 0 after abandoning half a run on
// Ctrl-C is the same lie as counting those pairs as ok. Failures carry their own stage code
// (see note); a run interrupted with no per-pair failure falls back to ExitEncode, which is
// what batch returned for every failure before, so no code outside the published contract can
// appear and scripts testing for 7 keep working.
func (t batchTally) exit() error {
	if t.failed == 0 && t.abandoned == 0 {
		return nil
	}
	code := t.code
	if code == ExitOK {
		code = ExitEncode
	}
	return &ExitError{Code: code, Message: ""}
}

// discoverPairs walks roots for *.arw files that have a sibling JPEG, returning
// sorted, de-duplicated Input records.
func discoverPairs(roots []string, outDir string) ([]arw2uhdr.Input, error) {
	seen := map[string]bool{}
	// outFrom records which ARW claimed each output path. -o DIR flattens every pair onto
	// filepath.Base, so two cards holding DSC01617.ARW used to race for one output file: the
	// run reported both as ok and left one of them behind. Refuse instead of guessing which
	// one the user meant -- silently renaming would break the ARW->output mapping scripts rely on.
	outFrom := map[string]string{}
	var pairs []arw2uhdr.Input
	var collision error
	add := func(arw string) {
		if seen[arw] || collision != nil {
			return
		}
		jpg := inferJPEG(arw)
		if jpg == "" {
			return
		}
		seen[arw] = true
		out := deriveOutput(jpg)
		if outDir != "" {
			out = filepath.Join(outDir, filepath.Base(out))
		}
		if prev, dup := outFrom[out]; dup {
			collision = fmt.Errorf("%s and %s would both be written to %s; "+
				"run them separately, or drop -o to write next to each JPEG", prev, arw, out)
			return
		}
		outFrom[out] = arw
		pairs = append(pairs, arw2uhdr.Input{ARW: arw, JPEG: jpg, Output: out})
	}
	for _, root := range roots {
		info, err := os.Stat(root)
		if err != nil {
			return nil, fmt.Errorf("cannot access %s: %w", root, err)
		}
		if !info.IsDir() {
			if isARW(root) {
				add(root)
			}
			continue
		}
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // skip unreadable entries
			}
			if !d.IsDir() && isARW(path) {
				add(path)
			}
			if collision != nil {
				return filepath.SkipAll
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if collision != nil {
			break
		}
	}
	if collision != nil {
		return nil, collision
	}
	slices.SortFunc(pairs, func(a, b arw2uhdr.Input) int { return strings.Compare(a.ARW, b.ARW) })
	return pairs, nil
}

func isARW(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".arw")
}
