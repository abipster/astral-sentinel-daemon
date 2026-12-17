package executor

import (
	"context"
	"fmt"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// countdown is one power-off countdown. Its goroutine owns the timer wait,
// the final check and the firing; e.mu guards state. A goroutine acts only
// while e.cd is still its countdown, so a cancel or an abort always wins.
type countdown struct {
	ev       policy.PoweroffStart
	deadline time.Time
	state    CountdownState
	timer    Timer
	stopped  chan struct{} // closed by stopLocked: cancel, abort or shutdown
	reset    chan struct{} // 1 slot: the timer was replaced, wait on the new one
	finished chan struct{} // closed when the goroutine exits
}

// running reports whether the countdown can still be stopped.
func (cd *countdown) running() bool {
	return cd.state == CountdownCounting || cd.state == CountdownChecking
}

// startCountdown starts a countdown for PoweroffStart. Its deadline is the
// engine's time plus the countdown, so a queue delay shortens the wait and
// never lengthens it. A PoweroffStart while a countdown runs is ignored,
// except a hard trip that ends sooner (see shortenCountdown).
func (e *Executor) startCountdown(ev policy.PoweroffStart) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	if old := e.cd; old != nil && (old.state != CountdownDone || e.issued) {
		if old.state == CountdownCounting && ev.HardTrip {
			e.shortenCountdown(old, ev)
			return
		}
		e.log.Warn("executor: ignoring PoweroffStart, a countdown is already running", "state", old.state)
		return
	}
	cd := &countdown{
		ev:       ev,
		deadline: ev.At.Add(ev.Countdown),
		state:    CountdownCounting,
		stopped:  make(chan struct{}),
		reset:    make(chan struct{}, 1),
		finished: make(chan struct{}),
	}
	e.cd = cd
	e.counters.CountdownsStarted++
	e.emit(report{
		phase: PhaseCountdownStarted, outcome: OutcomeOK, level: rankPoweroff,
		dryRun:  e.opt.DryRun || !ev.Armed,
		message: fmt.Sprintf("power-off in %s (hard trip: %t)", ev.Countdown, ev.HardTrip),
	})
	cd.timer = e.clock.NewTimer(max(0, cd.deadline.Sub(e.clock.Now())))
	go e.runCountdown(cd)
}

// shortenCountdown handles the second PoweroffStart of decision A: a hard
// trip while a countdown counts, with no abort and no level change. When
// its At + Countdown is earlier than the running deadline, the deadline
// moves there and the countdown takes the hard trip's flags and rule;
// otherwise the event is ignored. The event is reported before the new timer
// exists, so the outputs have it before the shortened deadline can fire
// (Rule 3). e.mu must be held and cd must be counting.
func (e *Executor) shortenCountdown(cd *countdown, ev policy.PoweroffStart) {
	deadline := ev.At.Add(ev.Countdown)
	if !deadline.Before(cd.deadline) {
		e.log.Info("executor: ignoring a hard trip that would not end the countdown sooner",
			"deadline", cd.deadline, "hard_trip_deadline", deadline)
		return
	}
	cd.ev, cd.deadline = ev, deadline
	e.emit(report{
		phase: PhaseCountdownStarted, outcome: OutcomeOK, level: rankPoweroff,
		dryRun:  e.opt.DryRun || !ev.Armed,
		message: fmt.Sprintf("power-off countdown shortened to %s by a hard trip", ev.Countdown),
	})
	cd.timer.Stop()
	cd.timer = e.clock.NewTimer(max(0, deadline.Sub(e.clock.Now())))
	select {
	case cd.reset <- struct{}{}:
	default:
	}
}

// abortCountdown stops a counting or checking countdown with reason. It
// also clears a done countdown that did not power off, so the next
// PoweroffStart can run.
func (e *Executor) abortCountdown(reason string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	cd := e.cd
	switch {
	case cd == nil:
	case cd.running():
		e.abortLocked(cd, reason)
	case cd.state == CountdownDone && !e.issued:
		e.cd = nil
	}
}

// abortLocked stops cd and reports the abort. e.mu must be held.
func (e *Executor) abortLocked(cd *countdown, reason string) {
	e.stopLocked(cd)
	e.counters.CountdownsAborted++
	e.emit(report{
		phase: PhaseCountdownAborted, outcome: OutcomeOK, level: rankPoweroff, reason: reason,
		dryRun: e.opt.DryRun || !cd.ev.Armed, message: "power-off countdown aborted: " + reason,
	})
}

// stopLocked stops cd's timer and goroutine and makes the executor idle.
// e.mu must be held and cd must be e.cd and running.
func (e *Executor) stopLocked(cd *countdown) {
	cd.timer.Stop()
	close(cd.stopped)
	e.cd = nil
}

// Cancel is the user cancelling the countdown. It stops the countdown at
// once, without waiting for the ladder worker, then calls CancelEngine. The
// countdown stays stopped even if CancelEngine fails. A dry-run or unarmed
// countdown that has ended can still be cancelled, as nothing was issued. It
// returns ErrNoCountdown when no countdown runs and ErrTooLate once the
// power-off has started.
func (e *Executor) Cancel(now time.Time) error {
	e.mu.Lock()
	cd := e.cd
	switch {
	case cd == nil:
		e.mu.Unlock()
		return ErrNoCountdown
	case cd.running():
		e.stopLocked(cd)
	case cd.state == CountdownDone && !e.issued:
		e.cd = nil // a dry-run or unarmed countdown ended: nothing happened, so it can be cancelled
	default:
		e.mu.Unlock()
		return ErrTooLate
	}
	e.counters.CountdownsCancelled++
	dry := e.opt.DryRun || !cd.ev.Armed
	e.mu.Unlock()

	err := e.d.CancelEngine(now)
	if err != nil {
		err = fmt.Errorf("executor: the countdown stopped, but the engine cancel failed: %w", err)
	}
	e.emit(report{
		phase: PhaseCountdownCancelled, outcome: outcomeOf(err), level: rankPoweroff, dryRun: dry,
		message: "power-off countdown cancelled", err: err,
	})
	return err
}

// runCountdown waits for the timer, runs the final check and, if it passes,
// fires the power-off actions.
func (e *Executor) runCountdown(cd *countdown) {
	defer close(cd.finished)
	defer e.recoverCountdown(cd)

	for fired := false; !fired; {
		e.mu.Lock()
		timer := cd.timer
		e.mu.Unlock()
		select {
		case <-cd.stopped:
			return
		case <-cd.reset: // shortened: wait on the new timer
		case <-timer.C():
			fired = true
		}
	}
	if !e.enterChecking(cd) {
		return
	}
	live, err := e.readLive(cd)
	now := e.now()
	pass, reason := finalCheck(e.poweroffRules, live, err, now, e.opt.FinalCheckMaxAge)

	e.mu.Lock()
	if e.cd != cd || cd.state != CountdownChecking {
		e.mu.Unlock() // a cancel or an abort won
		return
	}
	if !pass {
		e.abortLocked(cd, reason)
		e.mu.Unlock()
		e.endCountdown(now, reason)
		return
	}
	cd.state = CountdownFiring
	e.mu.Unlock()
	e.fire(cd)
}

// enterChecking moves cd from counting to checking and reports the final
// check. It returns false if cd was stopped meanwhile.
func (e *Executor) enterChecking(cd *countdown) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cd != cd || cd.state != CountdownCounting {
		return false
	}
	cd.state = CountdownChecking
	e.emit(report{
		phase: PhaseFinalCheck, outcome: OutcomeOK, level: rankPoweroff,
		dryRun: e.opt.DryRun || !cd.ev.Armed, message: "power-off countdown expired, final sensor check",
	})
	return true
}

// liveResult is what ReadLive returned.
type liveResult struct {
	readings policy.Readings
	err      error
}

// errFinalCheckTimeout is a live read that took longer than
// FinalCheckTimeout.
var errFinalCheckTimeout = fmt.Errorf("the live read took longer than the final check timeout")

// errCountdownStopped is a live read given up because the countdown stopped.
var errCountdownStopped = fmt.Errorf("the countdown stopped")

// readLive calls ReadLive in its own goroutine and waits at most
// FinalCheckTimeout, or until the countdown is stopped.
func (e *Executor) readLive(cd *countdown) (policy.Readings, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res := make(chan liveResult, 1)
	go func() {
		var r liveResult
		defer func() {
			if recover() != nil {
				r = liveResult{err: fmt.Errorf("the live read panicked")}
			}
			res <- r
		}()
		r.readings, r.err = e.d.Live.ReadLive(ctx)
	}()
	t := e.clock.NewTimer(e.opt.FinalCheckTimeout)
	defer t.Stop()
	select {
	case r := <-res:
		return r.readings, r.err
	case <-t.C():
		return nil, errFinalCheckTimeout
	case <-cd.stopped:
		return nil, errCountdownStopped
	}
}

// fire reports the power-off, then calls every action bound to poweroff in
// config order. Each gets DryRun unless the executor is live and the
// countdown armed (Rule 4). A failing action does not stop the next. There
// is no retry: when every action failed the engine is told the countdown
// ended, so a power-off rule that still holds starts a new one.
func (e *Executor) fire(cd *countdown) {
	dry := e.opt.DryRun || !cd.ev.Armed
	e.emit(report{
		phase: PhasePoweroff, outcome: OutcomeOK, level: rankPoweroff, dryRun: dry,
		message: "final check passed, powering off",
	})
	req := plugin.Request{
		Level: rankPoweroff, LevelName: string(config.LevelPoweroff), DryRun: dry,
		Reason: fmt.Sprintf("power-off countdown of %s expired and the final check passed", cd.ev.Countdown),
	}
	failed, issued := false, false
	for _, a := range e.d.Actions(config.LevelPoweroff) {
		res, err := callApply(context.Background(), a, req)
		e.countApply(err)
		if err != nil {
			failed = true
		} else if !dry {
			issued = true
			e.mu.Lock()
			e.issued = true
			e.mu.Unlock()
		}
		e.emit(report{
			phase: PhasePoweroff, outcome: outcomeOf(err), action: a.Name(), level: rankPoweroff,
			dryRun: dry, message: applyMessage(a, res, err), err: err,
		})
	}
	e.mu.Lock()
	cd.state = CountdownDone
	e.mu.Unlock()
	if failed && !issued {
		e.endCountdown(e.now(), ReasonPoweroffFailed)
	}
}

// endCountdown tells the engine the executor ended the countdown.
func (e *Executor) endCountdown(now time.Time, reason string) {
	if err := e.d.EndCountdown(now, reason); err != nil {
		e.log.Warn("executor: could not tell the engine the countdown ended", "reason", reason, "error", err)
	}
}

// recoverCountdown keeps a panic in the countdown goroutine from reaching
// the caller. A countdown that has not fired is aborted.
func (e *Executor) recoverCountdown(cd *countdown) {
	r := recover()
	if r == nil {
		return
	}
	e.log.Error("executor: the countdown controller panicked")
	e.mu.Lock()
	aborted := false
	if e.cd == cd {
		switch {
		case cd.running():
			e.abortLocked(cd, ReasonInternalError)
			aborted = true
		case cd.state == CountdownFiring:
			cd.state = CountdownDone
		}
	}
	e.mu.Unlock()
	if aborted {
		e.endCountdown(e.now(), ReasonInternalError)
	}
}
