package host

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrTimeout means a plugin call did not return within the host's
	// timeout. The call may still be running.
	ErrTimeout = errors.New("plugin call timed out")
	// ErrPanic means a plugin call panicked. The host recovered.
	ErrPanic = errors.New("plugin call panicked")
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
	ctx, cancel := context.WithTimeout(context.Background(), d)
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

// boundedErr is bounded for a call that returns only an error.
func boundedErr(d time.Duration, fn func(ctx context.Context) error) error {
	_, err := bounded(d, func(ctx context.Context) (struct{}, error) { return struct{}{}, fn(ctx) })
	return err
}
