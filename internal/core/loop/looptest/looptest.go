// Package looptest provides fakes for testing the run loop and the code that
// wires it: a manual clock, a recording sd_notify notifier and a scripted
// source. No fake touches the host.
package looptest

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/executor"
	"github.com/abipster/astral-sentinel-daemon/internal/core/loop"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// pollEvery is how often the Wait helpers look again.
const pollEvery = time.Millisecond

// WaitFor polls cond until it holds or within has passed, and reports
// whether it held.
func WaitFor(within time.Duration, cond func() bool) bool {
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

// Clock is a manual clock for both the loop (loop.Clock) and the executor
// (executor.Clock), so one time drives the whole daemon: time moves only on
// Advance. Its tickers drop ticks for a slow receiver, like time.Ticker.
type Clock struct {
	mu      sync.Mutex
	now     time.Time
	tickers []*ticker
	timers  []*timer
}

var (
	_ loop.Clock     = (*Clock)(nil)
	_ executor.Clock = (*Clock)(nil)
)

// NewClock returns a Clock set to start.
func NewClock(start time.Time) *Clock { return &Clock{now: start} }

// Now returns the clock's time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// NewTicker returns a ticker that fires every d of clock time.
func (c *Clock) NewTicker(d time.Duration) loop.Ticker {
	if d <= 0 {
		panic("looptest: NewTicker with a period of 0 or less")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &ticker{c: c, period: d, next: c.now.Add(d), ch: make(chan time.Time, 1)}
	c.tickers = append(c.tickers, t)
	return t
}

// Advance moves the clock forward by d. Each ticker that is due delivers
// one tick if its receiver has room, and moves to its next period after the
// new time: ticks in between are dropped.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	for _, t := range c.tickers {
		if t.next.After(c.now) {
			continue
		}
		select {
		case t.ch <- c.now:
		default:
		}
		for !t.next.After(c.now) {
			t.next = t.next.Add(t.period)
		}
	}
	slices.SortStableFunc(c.timers, func(a, b *timer) int { return a.at.Compare(b.at) })
	c.timers = slices.DeleteFunc(c.timers, func(t *timer) bool {
		if t.at.After(c.now) {
			return false
		}
		t.ch <- c.now // 1 slot, sent once
		return true
	})
}

// NewTimer returns a timer that fires once the clock reaches Now() + d. A d
// of 0 or less fires at once.
func (c *Clock) NewTimer(d time.Duration) executor.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &timer{c: c, at: c.now.Add(d), ch: make(chan time.Time, 1)}
	if d <= 0 {
		t.ch <- c.now
		return t
	}
	c.timers = append(c.timers, t)
	return t
}

// Timers returns how many timers wait to fire.
func (c *Clock) Timers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

type timer struct {
	c  *Clock
	at time.Time
	ch chan time.Time
}

func (t *timer) C() <-chan time.Time { return t.ch }

// Stop removes the timer. It returns false if it had already fired or been
// stopped.
func (t *timer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	n := len(t.c.timers)
	t.c.timers = slices.DeleteFunc(t.c.timers, func(x *timer) bool { return x == t })
	return len(t.c.timers) < n
}

// Tickers returns how many tickers are running.
func (c *Clock) Tickers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.tickers)
}

// WaitTickers waits until at least n tickers run, for at most within of
// real time.
func (c *Clock) WaitTickers(n int, within time.Duration) bool {
	return WaitFor(within, func() bool { return c.Tickers() >= n })
}

type ticker struct {
	c      *Clock
	period time.Duration
	next   time.Time
	ch     chan time.Time
}

func (t *ticker) C() <-chan time.Time { return t.ch }

func (t *ticker) Stop() {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	t.c.tickers = slices.DeleteFunc(t.c.tickers, func(x *ticker) bool { return x == t })
}

// Notifier records every state sent. It never fails unless Err is set.
type Notifier struct {
	mu     sync.Mutex
	states []string
	// Err, if set, is returned by every Notify, after recording.
	Err error
}

// Notify records state.
func (n *Notifier) Notify(state string) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.states = append(n.states, state)
	return n.Err == nil, n.Err
}

// States returns a copy of the recorded states, in order.
func (n *Notifier) States() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.states)
}

// Count returns how many times state was sent.
func (n *Notifier) Count(state string) int {
	c := 0
	for _, s := range n.States() {
		if s == state {
			c++
		}
	}
	return c
}

// Source is a scripted plugin.Source. Without ReadFunc it returns Values
// stamped with At (or the zero time) and no error.
type Source struct {
	SourceName string
	// ReadFunc, if set, does the read.
	ReadFunc func(ctx context.Context) (plugin.Sample, error)

	mu     sync.Mutex
	values map[string]float64
	at     func() time.Time
	reads  atomic.Int64
}

// NewSource returns a Source called name that reads values, stamped with
// the time at returns.
func NewSource(name string, at func() time.Time, values map[string]float64) *Source {
	return &Source{SourceName: name, at: at, values: values}
}

// Set replaces the values the next reads return.
func (s *Source) Set(values map[string]float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values = values
}

// Name returns SourceName.
func (s *Source) Name() string { return s.SourceName }

// Read counts the call and returns the scripted sample.
func (s *Source) Read(ctx context.Context) (plugin.Sample, error) {
	s.reads.Add(1)
	if s.ReadFunc != nil {
		return s.ReadFunc(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var at time.Time
	if s.at != nil {
		at = s.at()
	}
	return plugin.Sample{At: at, Values: maps(s.values)}, nil
}

// Reads returns how many times Read was called.
func (s *Source) Reads() int { return int(s.reads.Load()) }

// Close does nothing.
func (s *Source) Close() error { return nil }

func maps(m map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
