// Package bounded runs a source's read on its own goroutine so a read that
// hangs never blocks the caller (Rule 1).
package bounded

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// DefaultBudget is the read budget when a source sets none.
const DefaultBudget = 100 * time.Millisecond

type result struct {
	sample plugin.Sample
	err    error
}

type job struct {
	fn  func() (plugin.Sample, error)
	res chan result // buffered, so the reader never waits for a caller that left
}

// Reader runs reads one at a time on one goroutine.
type Reader struct {
	budget time.Duration
	jobs   chan job
	done   chan struct{}
	busy   atomic.Bool // a call is outstanding, even if its caller timed out
	once   sync.Once
}

// New starts a Reader whose Do waits at most budget. A budget that is not
// positive means DefaultBudget. Call Close when done.
func New(budget time.Duration) *Reader {
	if budget <= 0 {
		budget = DefaultBudget
	}
	r := &Reader{budget: budget, jobs: make(chan job), done: make(chan struct{})}
	go r.loop()
	return r
}

func (r *Reader) loop() {
	for {
		select {
		case j := <-r.jobs:
			res := run(j.fn)
			// Clear busy before publishing, so a caller woken by the
			// result can start its next read at once.
			r.busy.Store(false)
			j.res <- res
		case <-r.done:
			return
		}
	}
}

// run calls fn and turns a panic into an error, so the loop survives.
func run(fn func() (plugin.Sample, error)) (res result) {
	defer func() {
		if p := recover(); p != nil {
			res = result{err: fmt.Errorf("read panicked: %w", plugin.ErrReadFailed)}
		}
	}()
	s, err := fn()
	return result{sample: s, err: err}
}

// Do runs fn and waits up to the budget, or until ctx is done, for its
// result; then it returns plugin.ErrReadTimeout. While an earlier call is
// still outstanding Do starts nothing and returns ErrReadTimeout at once.
// The result of a call that timed out is dropped.
func (r *Reader) Do(ctx context.Context, fn func() (plugin.Sample, error)) (plugin.Sample, error) {
	if !r.busy.CompareAndSwap(false, true) {
		return plugin.Sample{}, fmt.Errorf("an earlier read is still outstanding: %w", plugin.ErrReadTimeout)
	}
	j := job{fn: fn, res: make(chan result, 1)}
	timer := time.NewTimer(r.budget)
	defer timer.Stop()

	select {
	case r.jobs <- j:
	case <-r.done:
		r.busy.Store(false)
		return plugin.Sample{}, fmt.Errorf("reader is closed: %w", plugin.ErrReadFailed)
	case <-timer.C:
		r.busy.Store(false)
		return plugin.Sample{}, fmt.Errorf("reader did not start: %w", plugin.ErrReadTimeout)
	case <-ctx.Done():
		r.busy.Store(false)
		return plugin.Sample{}, fmt.Errorf("canceled before the read started: %w", plugin.ErrReadTimeout)
	}

	select {
	case res := <-j.res:
		return res.sample, res.err
	case <-timer.C:
		return plugin.Sample{}, fmt.Errorf("no result within %s: %w", r.budget, plugin.ErrReadTimeout)
	case <-ctx.Done():
		return plugin.Sample{}, fmt.Errorf("canceled while reading: %w", plugin.ErrReadTimeout)
	}
}

// Close stops the reader goroutine once it is idle. A read that is stuck
// keeps its goroutine until it returns. Close is safe to call twice.
func (r *Reader) Close() {
	r.once.Do(func() { close(r.done) })
}
