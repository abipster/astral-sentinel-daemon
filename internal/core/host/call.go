package host

import (
	"context"
	"errors"
	"sync"
	"time"
)

var (
	// ErrTimeout means a plugin call did not return within the host's
	// timeout. The call may still be running.
	ErrTimeout = errors.New("plugin call timed out")
	// ErrPanic means a plugin call panicked. The host recovered.
	ErrPanic = errors.New("plugin call panicked")
	// ErrBusy means an earlier call to the same action has not returned yet,
	// usually because it timed out and is still running. The new call was
	// not made and is not queued.
	ErrBusy = errors.New("plugin call refused: an earlier call is still running")
)

// callResult is what a bounded call produced.
type callResult[T any] struct {
	val T
	err error
}

// bounded runs fn in its own goroutine and waits for it for at most d. It
// returns ErrTimeout if fn is still running then, and ErrPanic if fn
// panicked. The context given to fn is canceled when bounded returns. A call
// that ignores its context keeps running after a timeout, but it can no
// longer block the caller.
//
// The panic value is dropped: it may hold anything the plugin had at hand.
func bounded[T any](d time.Duration, fn func(ctx context.Context) (T, error)) (T, error) {
	return boundedIn(context.Background(), d, fn)
}

// boundedIn is bounded with a parent context: when parent ends, fn's context
// ends and the call gives up with the parent's error.
func boundedIn[T any](parent context.Context, d time.Duration, fn func(ctx context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(parent, d)
	defer cancel()
	done := make(chan callResult[T], 1)
	go func() {
		var r callResult[T]
		defer func() {
			if recover() != nil {
				r = callResult[T]{err: ErrPanic}
			}
			done <- r
		}()
		r.val, r.err = fn(ctx)
	}()
	select {
	case r := <-done:
		return r.val, expired(ctx, r.err)
	case <-ctx.Done():
		// fn may have finished at the same moment: prefer its answer.
		select {
		case r := <-done:
			return r.val, expired(ctx, r.err)
		default:
		}
		var zero T
		if parent.Err() != nil {
			return zero, parent.Err()
		}
		return zero, ErrTimeout
	}
}

// expired reports a call that gave up because its deadline passed as a
// timeout, whether the host or the plugin noticed first.
func expired(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil && errors.Is(err, context.DeadlineExceeded) {
		return ErrTimeout
	}
	return err
}

// inflight tracks the plugin call that is running, so that a call that timed
// out (and so was given up on) is still known until it returns.
type inflight struct {
	mu sync.Mutex
	ch chan struct{} // closed when the latest call returned; nil before the first
}

// begin marks a call as started and returns the function that marks it
// finished, which the call must run when the plugin returns. It returns nil
// when the earlier call has not returned yet.
func (f *inflight) begin() (end func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ch != nil {
		select {
		case <-f.ch:
		default:
			return nil
		}
	}
	ch := make(chan struct{})
	f.ch = ch
	return func() { close(ch) }
}

// idle is closed when no call is running.
func (f *inflight) idle() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ch == nil {
		return closed
	}
	return f.ch
}

var closed = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

// boundedErr is bounded for a call that returns only an error.
func boundedErr(d time.Duration, fn func(ctx context.Context) error) error {
	_, err := bounded(d, func(ctx context.Context) (struct{}, error) { return struct{}{}, fn(ctx) })
	return err
}
