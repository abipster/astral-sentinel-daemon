package executor_test

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/executor"
	"github.com/abipster/astral-sentinel-daemon/internal/core/executor/executortest"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// wait bounds every real-time wait of the tests. Tests only reach it when
// they fail.
const wait = 5 * time.Second

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// testConfig is a ladder on the max pin current. The power-off rules are
// above poweroffAbove (at pause) and poweroffAbove+2 (hard trip).
func testConfig(poweroffAbove float64) *config.Config {
	m := policy.MetricPinCurrentMax
	return &config.Config{
		Version: config.SchemaVersion,
		Sources: []config.RawBlock{{Type: "fake_source"}},
		Rules: []config.Rule{
			{Metric: m, Above: 8.5, For: time.Second, Level: config.LevelWarn},
			{Metric: m, Above: 9.0, For: time.Second, Level: config.LevelThrottle},
			{Metric: m, Above: 9.5, For: time.Second, Level: config.LevelLockClocks},
			{Metric: m, Above: 10.5, For: time.Second, Level: config.LevelPause},
			{Metric: m, Above: poweroffAbove, For: 15 * time.Second, AtLevel: config.LevelPause, Level: config.LevelPoweroff},
			{Metric: m, Above: poweroffAbove + 2, For: time.Second, Level: config.LevelPoweroff, HardTrip: true},
		},
		Settings: config.DefaultSettings(),
	}
}

// harness wires an executor to fakes.
type harness struct {
	t     *testing.T
	cfg   *config.Config
	opt   executor.Options
	clock *executortest.Clock
	rec   *executortest.Recorder
	log   *executortest.Log
	eng   *executortest.Engine
	acts  map[config.LevelName][]*executortest.Action

	mu   sync.Mutex
	live func(ctx context.Context) (policy.Readings, error)

	ex *executor.Executor
}

// newHarness binds actions by name to levels. Options start from the
// defaults with the startup sweep off.
func newHarness(t *testing.T, bind map[config.LevelName][]string) *harness {
	t.Helper()
	h := &harness{
		t:     t,
		cfg:   testConfig(9.5),
		opt:   executor.DefaultOptions(),
		clock: executortest.NewClock(t0),
		rec:   &executortest.Recorder{},
		log:   &executortest.Log{},
		eng:   &executortest.Engine{},
		acts:  map[config.LevelName][]*executortest.Action{},
	}
	h.opt.StartupSweep = false
	for l, names := range bind {
		for _, n := range names {
			h.acts[l] = append(h.acts[l], executortest.NewAction(n, h.log))
		}
	}
	h.setLive(func(context.Context) (policy.Readings, error) {
		return executortest.PinReadings(10.0, h.clock.Now()), nil
	})
	return h
}

// ladder binds two actions to each of warn, throttle, lock_clocks and pause
// and one to poweroff.
func ladder() map[config.LevelName][]string {
	return map[config.LevelName][]string{
		config.LevelWarn:       {"w1", "w2"},
		config.LevelThrottle:   {"t1", "t2"},
		config.LevelLockClocks: {"l1", "l2"},
		config.LevelPause:      {"p1", "p2"},
		config.LevelPoweroff:   {"off"},
	}
}

func (h *harness) act(name string) *executortest.Action {
	h.t.Helper()
	for _, list := range h.acts {
		for _, a := range list {
			if a.ActionName == name {
				return a
			}
		}
	}
	h.t.Fatalf("no action %q", name)
	return nil
}

func (h *harness) setLive(f func(ctx context.Context) (policy.Readings, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.live = f
}

func (h *harness) readLive(ctx context.Context) (policy.Readings, error) {
	h.mu.Lock()
	f := h.live
	h.mu.Unlock()
	return f(ctx)
}

func (h *harness) deps() executor.Deps {
	return executor.Deps{
		Actions:      executortest.Source(h.acts),
		Live:         executortest.LiveFunc(h.readLive),
		Emit:         h.rec,
		CancelEngine: h.eng.Cancel,
		EndCountdown: h.eng.CountdownEnded,
		Clock:        h.clock,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

// start builds and starts the executor and shuts it down at cleanup.
func (h *harness) start() *executor.Executor {
	h.t.Helper()
	ex, err := executor.New(h.cfg, h.deps(), h.opt)
	if err != nil {
		h.t.Fatal(err)
	}
	h.ex = ex
	if err := ex.Start(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = ex.Shutdown(ctx)
	})
	return ex
}

// level submits a LevelChanged from from to to.
func (h *harness) level(from, to config.LevelName) {
	dir := policy.Escalate
	if to.Rank() < from.Rank() || to == policy.LevelOK {
		dir = policy.Recover
	}
	h.ex.Submit(policy.LevelChanged{At: h.clock.Now(), From: from, To: to, Direction: dir})
}

// waitApplied waits until the applied level is l and the ladder is idle at
// it.
func (h *harness) waitApplied(l config.LevelName) {
	h.t.Helper()
	h.waitStatus("applied level "+string(l), func(s executor.Status) bool { return s.AppliedLevel == l })
}

func (h *harness) waitStatus(what string, cond func(executor.Status) bool) {
	h.t.Helper()
	deadline := time.Now().Add(wait)
	for !cond(h.ex.Status()) {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s; status %+v", what, h.ex.Status())
		}
		time.Sleep(time.Millisecond)
	}
}

// poweroffStart submits a PoweroffStart at the clock's time.
func (h *harness) poweroffStart(countdown time.Duration, armed, hardTrip bool) {
	h.ex.Submit(policy.PoweroffStart{At: h.clock.Now(), Countdown: countdown, Armed: armed, HardTrip: hardTrip})
}

// waitPhase waits for n events of phase p.
func (h *harness) waitPhase(p executor.Phase, n int) {
	h.t.Helper()
	if !h.rec.WaitPhase(p, n, wait) {
		h.t.Fatalf("timed out waiting for %d %s events; got %v", n, p, phases(h.rec.Events()))
	}
}

// opsOf returns the recorded calls of one op ("apply" or "revert").
func (h *harness) opsOf(op string) []string {
	var out []string
	for _, c := range h.log.Calls() {
		if c.Op == op {
			out = append(out, c.Action)
		}
	}
	return out
}

// poweroffCalls counts the calls of the power-off action.
func (h *harness) poweroffCalls() int {
	n := 0
	for _, c := range h.log.Calls() {
		if c.Action == "off" && c.Op == "apply" {
			n++
		}
	}
	return n
}

// phases lists the phase field of each event.
func phases(evs []plugin.Event) []string {
	var out []string
	for _, ev := range evs {
		out = append(out, ev.Fields[executor.FieldPhase])
	}
	return out
}

func wantOps(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
}

// settle gives background goroutines a moment, for tests that check that
// something does not happen.
func settle() { time.Sleep(20 * time.Millisecond) }
