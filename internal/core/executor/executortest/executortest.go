// Package executortest provides fakes for testing the executor and the code
// that wires it: a manual clock, an event recorder, scripted actions, a live
// reader and an engine stand-in. No fake touches the host.
package executortest

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/executor"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// pollEvery is how often the Wait helpers look again.
const pollEvery = time.Millisecond

// waitFor polls cond until it holds or within has passed.
func waitFor(within time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(within)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(pollEvery)
	}
}

// Clock is a manual executor.Clock: time moves only on Advance.
type Clock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*timer
}

// NewClock returns a Clock set to start.
func NewClock(start time.Time) *Clock { return &Clock{now: start} }

// Now returns the clock's time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// NewTimer returns a timer that fires once the clock reaches Now() + d. A
// d of 0 or less fires at once.
func (c *Clock) NewTimer(d time.Duration) executor.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &timer{clock: c, ch: make(chan time.Time, 1), at: c.now.Add(d)}
	if d <= 0 {
		t.ch <- c.now
		return t
	}
	c.timers = append(c.timers, t)
	return t
}

// Advance moves the clock forward by d and fires the timers that are due,
// earliest first.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	slices.SortStableFunc(c.timers, func(a, b *timer) int { return a.at.Compare(b.at) })
	kept := c.timers[:0]
	for _, t := range c.timers {
		if t.at.After(c.now) {
			kept = append(kept, t)
			continue
		}
		t.ch <- c.now
	}
	c.timers = kept
}

// Pending returns how many timers wait to fire.
func (c *Clock) Pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

// WaitPending waits until at least n timers wait to fire, for at most
// within of real time.
func (c *Clock) WaitPending(n int, within time.Duration) bool {
	return waitFor(within, func() bool { return c.Pending() >= n })
}

type timer struct {
	clock *Clock
	ch    chan time.Time
	at    time.Time
}

func (t *timer) C() <-chan time.Time { return t.ch }

func (t *timer) Stop() bool {
	c := t.clock
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, p := range c.timers {
		if p == t {
			c.timers = slices.Delete(c.timers, i, i+1)
			return true
		}
	}
	return false
}

// Recorder is an executor.Emitter that keeps every event.
type Recorder struct {
	mu     sync.Mutex
	events []plugin.Event
}

// Emit records ev. It never blocks.
func (r *Recorder) Emit(ev plugin.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

// Events returns a copy of the recorded events.
func (r *Recorder) Events() []plugin.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

// Phase returns the recorded events of a phase, in order.
func (r *Recorder) Phase(p executor.Phase) []plugin.Event {
	var out []plugin.Event
	for _, ev := range r.Events() {
		if ev.Fields[executor.FieldPhase] == string(p) {
			out = append(out, ev)
		}
	}
	return out
}

// WaitPhase waits until at least n events of phase p are recorded, for at
// most within of real time.
func (r *Recorder) WaitPhase(p executor.Phase, n int, within time.Duration) bool {
	return waitFor(within, func() bool { return len(r.Phase(p)) >= n })
}

// Call is one recorded action call.
type Call struct {
	Action string
	// Op is "apply" or "revert".
	Op    string
	Req   plugin.Request
	Saved plugin.State
}

// Log records the calls of several actions in one order.
type Log struct {
	mu    sync.Mutex
	calls []Call
}

func (l *Log) add(c Call) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, c)
}

// Calls returns a copy of the recorded calls.
func (l *Log) Calls() []Call {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

// Ops returns the calls as "op:action" strings, in order.
func (l *Log) Ops() []string {
	var out []string
	for _, c := range l.Calls() {
		out = append(out, c.Op+":"+c.Action)
	}
	return out
}

// WaitCalls waits until at least n calls are recorded, for at most within
// of real time.
func (l *Log) WaitCalls(n int, within time.Duration) bool {
	return waitFor(within, func() bool { return len(l.Calls()) >= n })
}

// Action is a scripted executor.Action. Set its funcs before the executor
// starts. By default Apply succeeds and saves the action's name (nil in a
// dry run), and Revert succeeds.
type Action struct {
	ActionName string
	Log        *Log
	ApplyFunc  func(ctx context.Context, req plugin.Request) (plugin.Result, error)
	RevertFunc func(ctx context.Context, saved plugin.State) error

	lateMu sync.Mutex
	busy   bool
	late   []plugin.State
}

// SetBusy sets what Busy reports, like host.ActionHandle after a timeout.
func (a *Action) SetBusy(b bool) {
	a.lateMu.Lock()
	defer a.lateMu.Unlock()
	a.busy = b
}

// Land ends a timed-out Apply that was still running: Busy turns false and
// saved is what LateSaved returns next (nothing for a nil saved).
func (a *Action) Land(saved plugin.State) {
	a.lateMu.Lock()
	defer a.lateMu.Unlock()
	a.busy = false
	if len(saved) > 0 {
		a.late = append(a.late, saved)
	}
}

// Busy implements executor.LateAction.
func (a *Action) Busy() bool {
	a.lateMu.Lock()
	defer a.lateMu.Unlock()
	return a.busy
}

// LateSaved implements executor.LateAction: it returns the Land values,
// oldest first, and forgets them.
func (a *Action) LateSaved() []plugin.State {
	a.lateMu.Lock()
	defer a.lateMu.Unlock()
	out := a.late
	a.late = nil
	return out
}

// NewAction returns an Action that records its calls in log.
func NewAction(name string, log *Log) *Action { return &Action{ActionName: name, Log: log} }

// Name returns the action's name.
func (a *Action) Name() string { return a.ActionName }

// Apply records the call, then runs ApplyFunc or the default.
func (a *Action) Apply(ctx context.Context, req plugin.Request) (plugin.Result, error) {
	a.Log.add(Call{Action: a.ActionName, Op: "apply", Req: req})
	if a.ApplyFunc != nil {
		return a.ApplyFunc(ctx, req)
	}
	if req.DryRun {
		return plugin.Result{Summary: "would apply"}, nil
	}
	return plugin.Result{Summary: "applied", Saved: plugin.State(a.ActionName)}, nil
}

// Revert records the call, then runs RevertFunc or succeeds.
func (a *Action) Revert(ctx context.Context, saved plugin.State) error {
	a.Log.add(Call{Action: a.ActionName, Op: "revert", Saved: saved})
	if a.RevertFunc != nil {
		return a.RevertFunc(ctx, saved)
	}
	return nil
}

// Source returns an executor.ActionSource over a fixed binding.
func Source(m map[config.LevelName][]*Action) executor.ActionSource {
	return func(l config.LevelName) []executor.Action {
		out := make([]executor.Action, len(m[l]))
		for i, a := range m[l] {
			out[i] = a
		}
		return out
	}
}

// LiveFunc is an executor.LiveReader backed by a function.
type LiveFunc func(ctx context.Context) (policy.Readings, error)

// ReadLive calls f.
func (f LiveFunc) ReadLive(ctx context.Context) (policy.Readings, error) { return f(ctx) }

// Ended is one CountdownEnded call.
type Ended struct {
	At     time.Time
	Reason string
}

// Engine stands in for the run loop's engine calls: pass Cancel as
// Deps.CancelEngine and CountdownEnded as Deps.EndCountdown.
type Engine struct {
	mu        sync.Mutex
	cancels   []time.Time
	ended     []Ended
	CancelErr error
}

// Cancel records the call and returns CancelErr.
func (e *Engine) Cancel(now time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cancels = append(e.cancels, now)
	return e.CancelErr
}

// CountdownEnded records the call.
func (e *Engine) CountdownEnded(now time.Time, reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ended = append(e.ended, Ended{At: now, Reason: reason})
	return nil
}

// Cancels returns the times Cancel was called with.
func (e *Engine) Cancels() []time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.cancels)
}

// EndedCalls returns the CountdownEnded calls.
func (e *Engine) EndedCalls() []Ended {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.ended)
}

// WaitEnded waits until at least n CountdownEnded calls are recorded, for
// at most within of real time.
func (e *Engine) WaitEnded(n int, within time.Duration) bool {
	return waitFor(within, func() bool { return len(e.EndedCalls()) >= n })
}

// PinReadings returns the six pin currents at amps, read at at.
func PinReadings(amps float64, at time.Time) policy.Readings {
	r := policy.Readings{}
	for n := 1; n <= 6; n++ {
		r[plugin.PinCurrent(n)] = policy.Reading{Value: amps, At: at}
	}
	return r
}
