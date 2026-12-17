package executor

import (
	"context"
	"errors"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
)

// FromHost returns the actions the host built for each level, in config
// order.
func FromHost(h *host.Host) ActionSource {
	return func(l config.LevelName) []Action {
		handles := h.Actions(l)
		out := make([]Action, len(handles))
		for i, a := range handles {
			out[i] = a
		}
		return out
	}
}

// errPanicked is a call that panicked in the executor's own recovery, for
// an Action that is not a host handle.
var errPanicked = errors.New("action call panicked")

// outcomeOf maps a call's error to its outcome.
func outcomeOf(err error) Outcome {
	switch {
	case err == nil:
		return OutcomeOK
	case errors.Is(err, host.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return OutcomeTimeout
	case errors.Is(err, host.ErrPanic), errors.Is(err, errPanicked):
		return OutcomePanic
	default:
		return OutcomeError
	}
}

// uncertain reports whether a failed Apply may have acted anyway.
func uncertain(err error) bool {
	o := outcomeOf(err)
	return o == OutcomeTimeout || o == OutcomePanic
}
