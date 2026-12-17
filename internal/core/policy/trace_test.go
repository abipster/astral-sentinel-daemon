package policy

import (
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// This file holds the trace-replay helper the scenario tests share. A trace
// is a run of 1 s ticks; tick n is at t0 + n s. Values are given per tick as
// raw metrics; every reading's At is the tick's own time unless a test says
// otherwise.

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// at returns the time of tick sec.
func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

// hours returns the tick number h hours after t0.
func hours(h int) int { return h * 3600 }

// otherPins is the current of the five pins a trace does not set.
const otherPins = 7.0

// pin returns raw readings with pin 1 at amps and the other five at 7.0 A.
func pin(amps float64) map[string]float64 {
	v := map[string]float64{plugin.PinCurrent(1): amps}
	for n := 2; n <= pinCount; n++ {
		v[plugin.PinCurrent(n)] = otherPins
	}
	return v
}

// pinsAt returns raw readings with the six pin currents given.
func pinsAt(amps ...float64) map[string]float64 {
	v := map[string]float64{}
	for i, a := range amps {
		v[plugin.PinCurrent(i+1)] = a
	}
	return v
}

// with returns v plus one more metric.
func with(v map[string]float64, metric string, value float64) map[string]float64 {
	out := map[string]float64{metric: value}
	for k, x := range v {
		out[k] = x
	}
	return out
}

// none is a tick with no readings at all.
var none = map[string]float64{}

// readingsAt turns raw values into Readings read at now.
func readingsAt(now time.Time, v map[string]float64) Readings {
	r := Readings{}
	for k, x := range v {
		r[k] = Reading{Value: x, At: now}
	}
	return r
}

// trace replays ticks against an engine and records every event and the
// level after each tick.
type trace struct {
	t      *testing.T
	e      *Engine
	events []Event
	levels map[int]config.LevelName
}

func newTrace(t *testing.T, cfg *config.Config) *trace {
	t.Helper()
	e, err := New(cfg, DefaultOptions())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return &trace{t: t, e: e, levels: map[int]config.LevelName{}}
}

// presetTrace returns a trace on the default preset.
func presetTrace(t *testing.T) *trace {
	t.Helper()
	return newTrace(t, preset(t))
}

func preset(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.LoadPreset()
	if err != nil {
		t.Fatalf("LoadPreset: %v", err)
	}
	return cfg
}

// tick runs one Step at tick sec and returns its events.
func (tr *trace) tick(sec int, v map[string]float64) []Event {
	return tr.stepWith(sec, readingsAt(at(sec), v))
}

// stepWith runs one Step at tick sec with readings as given.
func (tr *trace) stepWith(sec int, r Readings) []Event {
	ev := tr.e.Step(at(sec), r)
	tr.record(sec, ev)
	return ev
}

// hold runs ticks from..to inclusive with the same values and returns their
// events.
func (tr *trace) hold(from, to int, v map[string]float64) []Event {
	var ev []Event
	for s := from; s <= to; s++ {
		ev = append(ev, tr.tick(s, v)...)
	}
	return ev
}

// call runs a non-Step engine call at tick sec, such as Cancel.
func (tr *trace) call(sec int, f func(*Engine, time.Time) []Event) []Event {
	ev := f(tr.e, at(sec))
	tr.record(sec, ev)
	return ev
}

func (tr *trace) record(sec int, ev []Event) {
	tr.events = append(tr.events, ev...)
	tr.levels[sec] = tr.e.State().Level
}

// wantLevel checks the level recorded after tick sec.
func (tr *trace) wantLevel(sec int, want config.LevelName) {
	tr.t.Helper()
	if got, ok := tr.levels[sec]; !ok || got != want {
		tr.t.Errorf("level after t=%d = %q, want %q", sec, got, want)
	}
}

// eventsOf returns the events of type T, in order.
func eventsOf[T Event](ev []Event) []T {
	var out []T
	for _, e := range ev {
		if x, ok := e.(T); ok {
			out = append(out, x)
		}
	}
	return out
}

// firstAt returns the tick of the first event of type T that matches, or -1.
func firstAt[T Event](ev []Event, match func(T) bool) int {
	for _, x := range eventsOf[T](ev) {
		if match(x) {
			return int(x.Time().Sub(t0) / time.Second)
		}
	}
	return -1
}

// ruleIndex returns the index of the preset rule for level with threshold
// above, failing the test if there is none.
func ruleIndex(t *testing.T, cfg *config.Config, level config.LevelName, above float64) int {
	t.Helper()
	for i, r := range cfg.Rules {
		if r.Level == level && r.Above == above {
			return i
		}
	}
	t.Fatalf("no preset rule for %s above %v", level, above)
	return -1
}

// toPause drives a preset trace with a 9.6 A pin until pause (reached at
// t=12) and returns the next free tick.
func toPause(tr *trace) int {
	tr.t.Helper()
	tr.hold(0, 12, pin(9.6))
	tr.wantLevel(12, config.LevelPause)
	return 13
}

// toCountdown drives a preset trace with a 9.6 A pin until PoweroffStart
// (at t=28) and returns the next free tick.
func toCountdown(tr *trace) int {
	tr.t.Helper()
	ev := tr.hold(0, 28, pin(9.6))
	if n := len(eventsOf[PoweroffStart](ev)); n != 1 {
		tr.t.Fatalf("got %d PoweroffStart by t=28, want 1", n)
	}
	return 29
}
