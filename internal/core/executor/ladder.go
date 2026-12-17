package executor

import (
	"context"
	"errors"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// appliedEntry is an action the executor applied and will revert.
type appliedEntry struct {
	rank      int
	action    Action
	saved     plugin.State
	uncertain bool // timed out or panicked: see revertEntry

	// lateTaken is set once the late Saved values of a timed-out Apply were
	// taken from the action (LateAction). late holds those not yet reverted,
	// oldest first.
	lateTaken bool
	late      []plugin.State
}

// revertState is what Revert gets when no late values exist: the saved
// values, or nil for an uncertain entry.
func (a appliedEntry) revertState() plugin.State {
	if a.uncertain {
		return nil
	}
	return a.saved
}

// runLadder is the ladder worker. It makes every level call, one at a time.
func (e *Executor) runLadder(ctx context.Context) {
	defer close(e.ladderDone)
	if e.opt.StartupSweep {
		e.sweep(ctx)
	}
	for {
		select {
		case <-e.stop:
			return
		case <-e.wake:
			e.reconcile(ctx)
		}
	}
}

// sweep calls Revert(ctx, nil) on every configured action, highest level
// first and in reverse config order, to undo what a previous run may have
// left. In a dry run it only reports what it would do.
func (e *Executor) sweep(ctx context.Context) {
	for rank := len(config.LevelOrder); rank >= 1; rank-- {
		acts := e.d.Actions(levelName(rank))
		for i := len(acts) - 1; i >= 0; i-- {
			if e.isClosed() {
				return
			}
			a := acts[i]
			if e.opt.DryRun {
				e.emit(report{
					phase: PhaseStartupSweep, outcome: OutcomeSkipped, action: a.Name(), level: rank,
					dryRun: true, message: "startup_sweep " + a.Name() + ": would revert to its default",
				})
				continue
			}
			err := callRevert(ctx, a, nil)
			e.countRevert(err)
			e.emit(report{phase: PhaseStartupSweep, outcome: outcomeOf(err), action: a.Name(), level: rank, err: err})
		}
	}
}

// reconcile moves the applied level one level at a time to the desired one,
// re-reading the desired level after every step. The power-off level has no
// ladder step: the countdown runs its actions, so reconcile stops at pause.
func (e *Executor) reconcile(ctx context.Context) {
	e.retryPending(ctx)
	for {
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return
		}
		target := min(e.desired, rankPause)
		current, reason := e.applied, e.reason
		e.mu.Unlock()

		switch {
		case target > current:
			e.applyLevel(ctx, current+1, reason)
		case target < current:
			e.revertLevel(ctx, current)
		default:
			return
		}
	}
}

// applyLevel applies the actions of level rank in config order. A failing
// action does not stop the others.
func (e *Executor) applyLevel(ctx context.Context, rank int, reason string) {
	req := plugin.Request{
		Level: rank, LevelName: string(levelName(rank)), DryRun: e.opt.DryRun, Reason: reason,
	}
	for _, a := range e.d.Actions(levelName(rank)) {
		if e.isClosed() {
			return
		}
		res, err := callApply(ctx, a, req)
		e.countApply(err)
		e.keep(rank, a, res, err)
		e.emit(report{
			phase: PhaseApply, outcome: outcomeOf(err), action: a.Name(), level: rank,
			dryRun: e.opt.DryRun, message: applyMessage(a, res, err), err: err,
		})
	}
	e.mu.Lock()
	if !e.closed {
		e.applied = rank
	}
	e.mu.Unlock()
}

func applyMessage(a Action, res plugin.Result, err error) string {
	if err == nil && res.Summary != "" {
		return "apply " + a.Name() + ": " + res.Summary
	}
	return ""
}

// keep records an applied action for its revert. A dry run keeps nothing.
// A failed Apply is kept when it returned Saved values, or as uncertain
// after a timeout or a panic.
func (e *Executor) keep(rank int, a Action, res plugin.Result, err error) {
	if e.opt.DryRun {
		return
	}
	ent := appliedEntry{rank: rank, action: a, saved: res.Saved}
	switch {
	case err == nil:
	case uncertain(err):
		ent.uncertain = true
	case res.Saved == nil:
		return // failed and changed nothing
	}
	e.mu.Lock()
	e.stack = append(e.stack, ent)
	e.mu.Unlock()
}

// revertLevel reverts the applied actions of level rank, last applied
// first, each with its own saved values. A failed revert is reported and
// dropped. In a dry run nothing was kept: it reports what it would revert.
func (e *Executor) revertLevel(ctx context.Context, rank int) {
	if e.opt.DryRun {
		e.reportDryRevert(rank)
	}
	for {
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return
		}
		n := len(e.stack)
		if n == 0 || e.stack[n-1].rank != rank {
			e.applied = rank - 1
			e.mu.Unlock()
			return
		}
		ent := e.stack[n-1]
		e.stack = e.stack[:n-1]
		e.mu.Unlock()

		if rest := e.revertEntry(ctx, ent, callRevert, func(err error) {
			e.emit(report{phase: PhaseRevert, outcome: outcomeOf(err), action: ent.action.Name(), level: rank, err: err})
		}); rest != nil {
			e.park(*rest)
		}
	}
}

// revertCall makes one Revert call: callRevert, or boundedRevert at shutdown.
type revertCall func(ctx context.Context, a Action, saved plugin.State) error

// waitIdle waits until a LateAction is no longer busy, or ctx is done. It
// returns false at once for an action that cannot say.
func waitIdle(ctx context.Context, a Action) bool {
	la, ok := a.(LateAction)
	for ok && la.Busy() {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(busyPoll):
		}
	}
	return ok
}

// busyPoll is how often Shutdown looks at a busy action again.
const busyPoll = 5 * time.Millisecond

// revertEntry makes the Revert calls for ent and calls done with the result
// of each. It returns the rest of the entry when the action is busy, so the
// caller can try again later; it never waits.
//
// An entry whose Apply timed out may have changed the host later, so the
// executor must not revert it with nil while the late call can still land
// (Rule 5). With a LateAction it waits for Busy to clear (by parking the
// entry, see park), takes LateSaved and reverts with each late value, newest
// first, so the oldest, which holds the original values, is restored last.
// If the late call saved nothing, it reverts with nil.
func (e *Executor) revertEntry(ctx context.Context, ent appliedEntry, call revertCall, done func(error)) *appliedEntry {
	if la, ok := ent.action.(LateAction); ok && ent.uncertain && !ent.lateTaken {
		if la.Busy() {
			return &ent
		}
		ent.late, ent.lateTaken = la.LateSaved(), true
	}
	if len(ent.late) > 0 {
		for len(ent.late) > 0 {
			last := len(ent.late) - 1
			err := call(ctx, ent.action, ent.late[last])
			if errors.Is(err, host.ErrBusy) {
				return &ent
			}
			ent.late = ent.late[:last]
			e.countRevert(err)
			done(err)
		}
		return nil
	}
	err := call(ctx, ent.action, ent.revertState())
	if errors.Is(err, host.ErrBusy) {
		return &ent
	}
	e.countRevert(err)
	done(err)
	return nil
}

// park keeps an entry whose action was busy at its revert. It stays in the
// Status, with its saved values, and is retried at the next ladder wake and at
// Shutdown. The ladder worker does not wait for it, so later levels still
// move (Rule 1 holds anyway: the sampling loop never calls the executor).
func (e *Executor) park(ent appliedEntry) {
	e.mu.Lock()
	e.pending = append(e.pending, ent)
	e.mu.Unlock()
	e.log.Warn("executor: the action is busy, its revert waits", "action", ent.action.Name())
}

// retryPending tries again the reverts that found their action busy, last
// parked first.
func (e *Executor) retryPending(ctx context.Context) {
	e.mu.Lock()
	list := e.pending
	e.pending = nil
	closed := e.closed
	e.mu.Unlock()
	if closed {
		return
	}
	for i := len(list) - 1; i >= 0; i-- {
		ent := list[i]
		if rest := e.revertEntry(ctx, ent, callRevert, func(err error) {
			e.emit(report{phase: PhaseRevert, outcome: outcomeOf(err), action: ent.action.Name(), level: ent.rank, err: err})
		}); rest != nil {
			e.park(*rest)
		}
	}
}

func (e *Executor) reportDryRevert(rank int) {
	acts := e.d.Actions(levelName(rank))
	for i := len(acts) - 1; i >= 0; i-- {
		e.emit(report{
			phase: PhaseRevert, outcome: OutcomeSkipped, action: acts[i].Name(), level: rank,
			dryRun: true, message: "revert " + acts[i].Name() + ": would revert",
		})
	}
}
