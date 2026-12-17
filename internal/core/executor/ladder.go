package executor

import (
	"context"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// appliedEntry is an action the executor applied and will revert.
type appliedEntry struct {
	rank      int
	action    Action
	saved     plugin.State
	uncertain bool // timed out or panicked: revert with nil
}

// revertState is what Revert gets: the saved values, or nil for an
// uncertain entry.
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

		err := callRevert(ctx, ent.action, ent.revertState())
		e.countRevert(err)
		e.emit(report{phase: PhaseRevert, outcome: outcomeOf(err), action: ent.action.Name(), level: rank, err: err})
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
