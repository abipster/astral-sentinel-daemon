package loop_test

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/availability"
	"github.com/abipster/astral-sentinel-daemon/internal/core/dispatch"
	"github.com/abipster/astral-sentinel-daemon/internal/core/loop"
	"github.com/abipster/astral-sentinel-daemon/internal/core/loop/looptest"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// wait is how long a test waits in real time for something asynchronous.
const wait = 5 * time.Second

// order records calls of several fakes in one sequence.
type order struct {
	mu  sync.Mutex
	ops []string
}

func (o *order) add(op string) {
	if o == nil {
		return
	}
	o.mu.Lock()
	o.ops = append(o.ops, op)
	o.mu.Unlock()
}

func (o *order) list() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.ops)
}

// step is one recorded Engine.Step.
type step struct {
	now time.Time
	r   policy.Readings
}

// fakeEngine records its steps. stepFunc, if set, makes the events.
type fakeEngine struct {
	mu       sync.Mutex
	steps    []step
	stepFunc func(now time.Time, r policy.Readings) []policy.Event
	cancels  []time.Time
	ended    []string
}

func (e *fakeEngine) Step(now time.Time, r policy.Readings) []policy.Event {
	e.mu.Lock()
	e.steps = append(e.steps, step{now, r})
	f := e.stepFunc
	e.mu.Unlock()
	if f != nil {
		return f(now, r)
	}
	return nil
}

func (e *fakeEngine) Cancel(now time.Time) []policy.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cancels = append(e.cancels, now)
	return []policy.Event{policy.PoweroffAbort{At: now, Reason: policy.ReasonCancelled}}
}

func (e *fakeEngine) CountdownEnded(now time.Time, reason string) []policy.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ended = append(e.ended, reason)
	return []policy.Event{policy.PoweroffAbort{At: now, Reason: reason}}
}

func (e *fakeEngine) State() policy.State { return policy.State{Level: policy.LevelOK} }

func (e *fakeEngine) Steps() []step {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.steps)
}

// fakeDispatcher records every event. dispatchFunc, if set, runs first.
type fakeDispatcher struct {
	mu           sync.Mutex
	evs          []any
	dispatchFunc func()
	order        *order
}

func (d *fakeDispatcher) Dispatch(_ time.Time, evs ...any) dispatch.Receipt {
	if d.dispatchFunc != nil {
		d.dispatchFunc()
	}
	d.mu.Lock()
	d.evs = append(d.evs, evs...)
	d.mu.Unlock()
	d.order.add("dispatch")
	return dispatch.Receipt{}
}

func (d *fakeDispatcher) Events() []any {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.evs)
}

// fakeExecutor records the events and the shutdown.
type fakeExecutor struct {
	mu           sync.Mutex
	evs          []policy.Event
	submitFunc   func()
	shutdownFunc func(ctx context.Context) error
	order        *order
}

func (x *fakeExecutor) Submit(ev policy.Event) {
	if x.submitFunc != nil {
		x.submitFunc()
	}
	x.mu.Lock()
	x.evs = append(x.evs, ev)
	x.mu.Unlock()
	x.order.add("submit")
}

func (x *fakeExecutor) Shutdown(ctx context.Context) error {
	x.order.add("executor shutdown")
	if x.shutdownFunc != nil {
		return x.shutdownFunc(ctx)
	}
	return nil
}

func (x *fakeExecutor) Events() []policy.Event {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.evs)
}

// passAvailability gives every successful sample to the engine, minus the
// hidden sources.
type passAvailability struct{ hide map[string]bool }

func (a passAvailability) Step(_ time.Time, results []availability.Result) availability.Output {
	var out availability.Output
	for _, r := range results {
		if r.Err == nil && !a.hide[r.Source] {
			out.Samples = append(out.Samples, r.Sample)
		}
	}
	return out
}

// harness runs a loop over fakes.
type harness struct {
	t     *testing.T
	clock *looptest.Clock
	note  *looptest.Notifier
	eng   *fakeEngine
	dsp   *fakeDispatcher
	exe   *fakeExecutor
	av    loop.Availability
	opt   loop.Options
	srcs  []plugin.Source
	l     *loop.Loop

	cancel context.CancelFunc
	done   chan error
}

// newHarness returns a harness with interval 200ms, no watchdog and fakes
// that do nothing. Change its fields, then call start.
func newHarness(t *testing.T, srcs ...plugin.Source) *harness {
	h := &harness{
		t: t, clock: looptest.NewClock(t0), note: &looptest.Notifier{},
		eng: &fakeEngine{}, dsp: &fakeDispatcher{}, exe: &fakeExecutor{},
		av: passAvailability{}, srcs: srcs,
	}
	h.opt = loop.Options{
		Interval: 200 * time.Millisecond, ReadDeadline: 100 * time.Millisecond,
		WatchdogInterval: -1, NotifyWait: 50 * time.Millisecond, StopTimeout: 2 * time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return h
}

// start builds and runs the loop and waits for its tickers. Cleanup stops
// it.
func (h *harness) start(tickers int) *harness {
	h.t.Helper()
	h.opt.Clock, h.opt.Notifier = h.clock, h.note
	l, err := loop.New(h.srcs, h.av, h.eng, h.dsp, h.exe, h.opt)
	if err != nil {
		h.t.Fatalf("New: %v", err)
	}
	h.l = l
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel, h.done = cancel, make(chan error, 1)
	go func() { h.done <- l.Run(ctx) }()
	h.t.Cleanup(func() { _ = h.stop() })
	if !h.clock.WaitTickers(tickers, wait) {
		h.t.Fatalf("the loop did not start its %d tickers", tickers)
	}
	return h
}

// stop cancels Run and returns its error. Later calls return nil.
func (h *harness) stop() error {
	if h.cancel == nil {
		return nil
	}
	h.cancel()
	h.cancel = nil
	select {
	case err := <-h.done:
		return err
	case <-time.After(wait):
		h.t.Fatal("Run did not return")
		return nil
	}
}

// tick advances the clock by the interval and waits for the tick to end.
func (h *harness) tick() {
	h.t.Helper()
	n := h.l.Stats().Ticks
	h.clock.Advance(h.opt.Interval)
	if !looptest.WaitFor(wait, func() bool { return h.l.Stats().Ticks > n }) {
		h.t.Fatalf("tick %d did not complete", n+1)
	}
}

func values(kv ...any) map[string]float64 {
	m := map[string]float64{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1].(float64)
	}
	return m
}
