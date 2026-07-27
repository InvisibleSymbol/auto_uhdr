package imaging

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"sync"
)

// WorkerPanic wraps a panic that escaped a [ParallelBands] worker goroutine. A
// panic on a goroutine the caller did not start is unrecoverable — it takes the
// whole process down — so ParallelBands catches it and re-panics with this value
// on the caller's goroutine, where recover() can see it. Value is the original
// panic value and Stack is the worker's stack at the point it panicked.
type WorkerPanic struct {
	Value any
	Stack []byte
}

func (p WorkerPanic) Error() string {
	return fmt.Sprintf("imaging: panic in parallel worker: %v\n\nworker goroutine stack:\n%s", p.Value, p.Stack)
}

func (p WorkerPanic) String() string { return p.Error() }

// Unwrap exposes the original panic value when it was an error, so callers can
// use errors.Is/errors.As on a recovered WorkerPanic.
func (p WorkerPanic) Unwrap() error {
	err, _ := p.Value.(error)
	return err
}

// ParallelBands splits [0,n) into up to GOMAXPROCS contiguous bands and runs
// fn(lo,hi) for each concurrently, blocking until all bands finish. It is the
// single work-splitting primitive the image loops build on (rows, columns, or
// flat pixel ranges — the caller decides what n means).
//
// If fn panics in a worker, ParallelBands re-panics with a [WorkerPanic] on the
// caller's goroutine once every band has finished, so the caller's recover()
// works. Without that the panic would kill the process outright.
//
// A non-positive n is a no-op — an empty image has no rows to split — as is a nil
// fn, which is what a zero-value stage struct hands over.
func ParallelBands(n int, fn func(lo, hi int)) {
	if n <= 0 || fn == nil {
		return
	}
	workers := min(runtime.GOMAXPROCS(0), n)
	if workers <= 1 {
		fn(0, n)
		return
	}
	band := (n + workers - 1) / workers
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		failed bool
		first  WorkerPanic
	)
	for lo := 0; lo < n; lo += band {
		wg.Add(1)
		go func(lo, hi int) {
			defer wg.Done()
			defer func() {
				r := recover()
				if r == nil {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if !failed {
					failed, first = true, WorkerPanic{Value: r, Stack: debug.Stack()}
				}
			}()
			fn(lo, hi)
		}(lo, min(lo+band, n))
	}
	wg.Wait()
	if failed {
		panic(first)
	}
}

// ParallelRows runs fn over horizontal bands of an h-row image. It is a named
// alias for [ParallelBands] that reads naturally at per-row loops; use ParallelBands
// directly when the bands are columns or flat pixel ranges.
func ParallelRows(h int, fn func(y0, y1 int)) { ParallelBands(h, fn) }
