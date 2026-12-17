package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/loop/looptest"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// The end-to-end tests run the real wiring of run (host, availability,
// engine, dispatcher, journal, executor, loop, control API, sample sinks)
// over fake plugins registered here, with one manual clock. No real action
// runs: the actions are fakes and power-off is not armed.

// world is the state the fake plugins share with the running test. The
// tests in this package do not run in parallel.
type world struct {
	clock *looptest.Clock

	mu      sync.Mutex
	pins    float64
	lost    bool     // the source fails every read
	ops     []string // "apply:<id>[:dry]" and "revert:<id>:<saved>"
	events  []plugin.Event
	samples []plugin.Snapshot
}

var current *world

func (w *world) setPins(a float64) {
	w.mu.Lock()
	w.pins = a
	w.mu.Unlock()
}

func (w *world) add(op string) {
	w.mu.Lock()
	w.ops = append(w.ops, op)
	w.mu.Unlock()
}

func (w *world) opList() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.ops)
}

func (w *world) hasOp(op string) bool { return slices.Contains(w.opList(), op) }

func (w *world) eventNames() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, ev := range w.events {
		out = append(out, string(ev.Kind)+"/"+ev.Fields["name"]+ev.Fields["phase"])
	}
	return out
}

// pinSource reads the world's pin current on all six pins.
type pinSource struct{}

func (pinSource) Name() string { return "e2e_pins" }

func (pinSource) Read(context.Context) (plugin.Sample, error) {
	w := current
	w.mu.Lock()
	a, lost := w.pins, w.lost
	w.mu.Unlock()
	if lost {
		return plugin.Sample{}, plugin.ErrDeviceGone
	}
	vals := map[string]float64{}
	for n := 1; n <= 6; n++ {
		vals[plugin.PinCurrent(n)] = a
		vals[plugin.PinVoltage(n)] = 12
	}
	return plugin.Sample{At: w.clock.Now(), Values: vals}, nil
}

func (pinSource) Close() error { return nil }

// fakeAction records its calls in the world. It saves its id.
type fakeAction struct{ id string }

func (a fakeAction) Name() string { return "e2e_action" }

func (a fakeAction) Apply(_ context.Context, req plugin.Request) (plugin.Result, error) {
	if req.DryRun {
		current.add("apply:" + a.id + ":dry")
		return plugin.Result{Summary: "would act"}, nil
	}
	current.add("apply:" + a.id)
	return plugin.Result{Summary: "acted", Saved: plugin.State(a.id)}, nil
}

func (a fakeAction) Revert(_ context.Context, saved plugin.State) error {
	current.add("revert:" + a.id + ":" + string(saved))
	return nil
}

func (a fakeAction) Close() error { return nil }

// fakeOutput records the events and the snapshots.
type fakeOutput struct{}

func (fakeOutput) Name() string { return "e2e_output" }

func (fakeOutput) Handle(_ context.Context, ev plugin.Event) error {
	current.mu.Lock()
	current.events = append(current.events, ev)
	current.mu.Unlock()
	return nil
}

func (fakeOutput) Observe(s plugin.Snapshot) {
	current.mu.Lock()
	current.samples = append(current.samples, s)
	current.mu.Unlock()
}

func (fakeOutput) Close() error { return nil }

var registerFakes = sync.OnceFunc(func() {
	plugin.RegisterSource("e2e_pins", func(plugin.SourceConfig) (plugin.Source, error) { return pinSource{}, nil })
	plugin.RegisterAction("e2e_action", func(cfg plugin.ActionConfig, _ plugin.Env) (plugin.Action, error) {
		var o struct {
			ID string `yaml:"id"`
		}
		if err := plugin.DecodeOptions(cfg.Raw, &o); err != nil {
			return nil, err
		}
		return fakeAction{id: o.ID}, nil
	})
	plugin.RegisterOutput("e2e_output", func(plugin.OutputConfig, plugin.Env) (plugin.Output, error) {
		return fakeOutput{}, nil
	})
})

const e2eConfig = `version: 1
sources: [e2e_pins]
rules:
  - {metric: gpu.pin_current_max, above: 9.0, for: 1s, level: throttle}
  - {metric: gpu.pin_current_max, above: 11.0, for: 1s, level: poweroff}
  - {metric: gpu.pin_current_max, above: 13.0, for: 200ms, level: poweroff, hard_trip: true}
levels:
  throttle: {actions: [{type: e2e_action, id: limit}]}
  pause: {actions: [{type: e2e_action, id: freeze}]}
  poweroff: {actions: [{type: e2e_action, id: off}]}
outputs:
  - {type: e2e_output}
settings:
  sample_interval: 200ms
  recovery: {metric: gpu.pin_current_max, below: 8.0, window: 1s}
  poweroff: {countdown: 2s, hard_trip_countdown: 1s, cancel_holdoff: 1m}
`

// e2e is a running daemon over the fakes.
type e2e struct {
	t       *testing.T
	w       *world
	d       *daemon
	note    *looptest.Notifier
	journal *safeBuffer
	socket  string
	http    *http.Client
	stop    func() error
}

func startE2E(t *testing.T) *e2e {
	t.Helper()
	registerFakes()
	t.Setenv("WATCHDOG_USEC", "")
	w := &world{clock: looptest.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)), pins: 5}
	current = w

	cfg, err := config.Parse(strings.NewReader(e2eConfig))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "e2e") // short: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	e := &e2e{
		t: t, w: w, note: &looptest.Notifier{}, journal: &safeBuffer{},
		socket: filepath.Join(dir, "control.sock"),
	}
	e.d, err = buildDaemon(cfg, noEnv, daemonDeps{
		clock: w.clock, notifier: e.note, socketPath: e.socket,
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), journal: e.journal,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.http = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", e.socket)
		},
	}}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.d.run(ctx, func() {}) }()
	stopped := false
	e.stop = func() error {
		if stopped {
			return nil
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("the daemon did not stop")
			return nil
		}
	}
	t.Cleanup(func() { _ = e.stop() })
	if !w.clock.WaitTickers(1, 5*time.Second) {
		t.Fatal("the loop did not start")
	}
	if !looptest.WaitFor(5*time.Second, func() bool { _, err := os.Stat(e.socket); return err == nil }) {
		t.Fatal("the control API did not start")
	}
	// The startup sweep restores every action first (Rule 5).
	e.waitOp("revert:limit:")
	return e
}

// advance moves the clock by d, one tick at a time, waiting for each tick.
func (e *e2e) advance(d time.Duration) {
	e.t.Helper()
	const step = 200 * time.Millisecond
	for elapsed := time.Duration(0); elapsed < d; elapsed += step {
		n := e.d.loop.Stats().Ticks
		e.w.clock.Advance(step)
		if !looptest.WaitFor(5*time.Second, func() bool { return e.d.loop.Stats().Ticks > n }) {
			e.t.Fatalf("tick %d did not complete", n+1)
		}
	}
}

func (e *e2e) waitOp(op string) {
	e.t.Helper()
	if !looptest.WaitFor(5*time.Second, func() bool { return e.w.hasOp(op) }) {
		e.t.Fatalf("no %q in %v", op, e.w.opList())
	}
}

type statusBody struct {
	Level struct {
		Number int    `json:"number"`
		Name   string `json:"name"`
	} `json:"level"`
	Countdown *struct {
		Armed bool   `json:"armed"`
		Rule  string `json:"rule"`
	} `json:"countdown"`
	Sources []struct {
		Name, State string
	} `json:"sources"`
	Values map[string]float64 `json:"values"`
}

func (e *e2e) status() statusBody {
	e.t.Helper()
	resp, err := e.http.Get("http://unix/v1/status")
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var b statusBody
	if err := json.NewDecoder(resp.Body).Decode(&b); err != nil {
		e.t.Fatal(err)
	}
	return b
}

// waitLevel waits until the served status is at level name.
func (e *e2e) waitLevel(name string) statusBody {
	e.t.Helper()
	var b statusBody
	if !looptest.WaitFor(5*time.Second, func() bool { b = e.status(); return b.Level.Name == name }) {
		e.t.Fatalf("served level = %q, want %q", b.Level.Name, name)
	}
	return b
}

func (e *e2e) cancelPoweroff() string {
	e.t.Helper()
	resp, err := e.http.Post("http://unix/v1/cancel", "application/json", nil)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var b struct{ Result string }
	if err := json.NewDecoder(resp.Body).Decode(&b); err != nil {
		e.t.Fatal(err)
	}
	return b.Result
}

// TestE2E_Trace drives healthy → high pin → escalation → actions (power-off
// in dry-run) → recovery → revert through the real wiring.
func TestE2E_Trace(t *testing.T) {
	e := startE2E(t)

	// Healthy: no action, READY sent, status served.
	e.advance(time.Second)
	st := e.waitLevel("ok")
	if st.Values["gpu.pin_current_max"] != 5 || len(st.Sources) != 1 || st.Sources[0].State != "available" {
		t.Fatalf("status = %+v", st)
	}
	if e.note.Count("READY=1") != 1 {
		t.Errorf("READY sent %d times", e.note.Count("READY=1"))
	}

	// High pin: throttle after the 1s dwell, its action applied for real.
	e.w.setPins(10)
	e.advance(1400 * time.Millisecond)
	e.waitOp("apply:limit")
	e.waitLevel("throttle")

	// Higher: power-off countdown; pause applied; the countdown expires, the
	// final check passes on a live read and power-off runs in dry-run.
	e.w.setPins(12)
	e.advance(1400 * time.Millisecond)
	e.waitOp("apply:freeze")
	st = e.waitLevel("poweroff")
	if st.Countdown == nil || st.Countdown.Armed || st.Countdown.Rule != "rules[1]" {
		t.Fatalf("countdown = %+v, want an unarmed countdown of rules[1]", st.Countdown)
	}
	e.advance(2400 * time.Millisecond)
	e.waitOp("apply:off:dry")
	if e.w.hasOp("apply:off") {
		t.Fatal("power-off ran for real without settings.poweroff.armed")
	}

	// Recovery: the countdown aborts, the levels step down one window at a
	// time and the actions are reverted with their saved values, last first.
	e.w.setPins(5)
	e.advance(6 * time.Second)
	e.waitLevel("ok")
	e.waitOp("revert:limit:limit")
	ops := e.w.opList()
	freeze, limit := slices.Index(ops, "revert:freeze:freeze"), slices.Index(ops, "revert:limit:limit")
	if freeze < 0 || limit < freeze {
		t.Fatalf("ops = %v, want freeze reverted before limit", ops)
	}

	// Outputs got the alerts and the action results; sinks got snapshots.
	looptest.WaitFor(5*time.Second, func() bool { return slices.Contains(e.w.eventNames(), "recovery/recovered") })
	names := e.w.eventNames()
	for _, want := range []string{
		"level_change/level_changed", "alert/poweroff_start", "action_result/poweroff",
		"alert/poweroff_abort", "recovery/recovered",
	} {
		if !slices.Contains(names, want) {
			t.Errorf("outputs never got %s: %v", want, names)
		}
	}
	e.w.mu.Lock()
	nSamples := len(e.w.samples)
	last := e.w.samples[nSamples-1]
	e.w.mu.Unlock()
	if nSamples < 10 || last.Values["gpu.pin_spread"] != 0 || last.Loop.Ticks == 0 || len(last.Sources) != 1 {
		t.Errorf("sample sink: %d snapshots, last %+v", nSamples, last)
	}

	if err := e.stop(); err != nil {
		t.Fatalf("run = %v", err)
	}
	for _, want := range []string{"poweroff_start", "poweroff_abort", "msg=breach"} {
		if !strings.Contains(e.journal.String(), want) {
			t.Errorf("journal has no %q:\n%s", want, e.journal.String())
		}
	}
	if e.note.Count("STOPPING=1") != 1 {
		t.Errorf("states = %v, want STOPPING=1", e.note.States())
	}
}

// TestE2E_HardTripShortensTheCountdown: a hard trip during a normal 2s
// countdown makes the executor shorten it to the 1s hard-trip countdown, so
// the (dry-run) power-off runs before the normal deadline.
func TestE2E_HardTripShortensTheCountdown(t *testing.T) {
	e := startE2E(t)
	e.w.setPins(12)
	e.advance(1400 * time.Millisecond)
	st := e.waitLevel("poweroff")
	if st.Countdown == nil || st.Countdown.Rule != "rules[1]" {
		t.Fatalf("countdown = %+v, want the normal countdown of rules[1]", st.Countdown)
	}
	e.w.setPins(14)
	e.advance(400 * time.Millisecond) // the hard trip fires and shortens it
	looptest.WaitFor(5*time.Second, func() bool {
		return slices.Contains(e.w.eventNames(), "alert/poweroff_start") && e.status().Countdown != nil &&
			e.status().Countdown.Rule == "rules[2]"
	})
	if c := e.status().Countdown; c == nil || c.Rule != "rules[2]" {
		t.Fatalf("countdown = %+v, want the hard trip's rules[2]", c)
	}
	e.advance(800 * time.Millisecond)
	if e.w.hasOp("apply:off:dry") {
		t.Fatalf("power-off ran before the shortened deadline: %v", e.w.opList())
	}
	e.advance(400 * time.Millisecond) // past the shortened deadline, before the normal one
	e.waitOp("apply:off:dry")
	if e.w.hasOp("apply:off") {
		t.Fatal("power-off ran for real without settings.poweroff.armed")
	}
}

// TestE2E_CancelThroughTheAPI: POST /v1/cancel reaches the executor and the
// engine, which goes back to pause, and power-off never runs.
func TestE2E_CancelThroughTheAPI(t *testing.T) {
	e := startE2E(t)
	if got := e.cancelPoweroff(); got != "no_countdown" {
		t.Fatalf("cancel with no countdown = %q", got)
	}
	e.w.setPins(12)
	e.advance(1400 * time.Millisecond)
	e.waitLevel("poweroff")
	if got := e.cancelPoweroff(); got != "cancelled" {
		t.Fatalf("cancel = %q, want cancelled", got)
	}
	if s := e.d.loop.EngineState(); s.Level != config.LevelPause || s.Countdown != nil {
		t.Fatalf("engine = %+v, want pause with no countdown", s)
	}
	e.advance(3 * time.Second) // past the countdown: nothing fires
	e.waitLevel("pause")
	if slices.ContainsFunc(e.w.opList(), func(op string) bool { return strings.HasPrefix(op, "apply:off") }) {
		t.Fatalf("power-off ran after the cancel: %v", e.w.opList())
	}
	if c := e.d.exe.Status().Counters.CountdownsCancelled; c != 1 {
		t.Errorf("CountdownsCancelled = %d", c)
	}
}

// TestE2E_SensorLossNeverPowersOff: the source vanishes during a countdown.
// The countdown aborts with signal_lost and power-off never runs (Rule 2).
func TestE2E_SensorLossNeverPowersOff(t *testing.T) {
	e := startE2E(t)
	e.w.setPins(12)
	e.advance(1400 * time.Millisecond)
	e.waitLevel("poweroff")
	e.w.mu.Lock()
	e.w.lost = true
	e.w.mu.Unlock()
	e.advance(3 * time.Second)
	st := e.waitLevel("pause")
	if _, ok := st.Values["gpu.pin_current_max"]; ok || st.Sources[0].State != "unavailable" {
		t.Fatalf("status = %+v, want the lost metric absent, never 0", st)
	}
	if slices.ContainsFunc(e.w.opList(), func(op string) bool { return strings.HasPrefix(op, "apply:off") }) {
		t.Fatalf("power-off ran on sensor loss: %v", e.w.opList())
	}
	if !strings.Contains(e.journal.String(), "reason=signal_lost") {
		t.Errorf("journal:\n%s", e.journal.String())
	}
}

// TestActionFailure covers the journal line of a failed action call.
func TestActionFailure(t *testing.T) {
	ev := func(phase, status string) plugin.Event {
		return plugin.Event{LevelName: "throttle", Fields: map[string]string{
			"action": "a", "phase": phase, "status": status,
		}}
	}
	tests := []struct {
		ev          plugin.Event
		ok          bool
		phase, kind string
	}{
		{ev("apply", "ok"), false, "", ""},
		{ev("startup_sweep", "skipped"), false, "", ""},
		{plugin.Event{Fields: map[string]string{"phase": "final_check", "status": "error"}}, false, "", ""},
		{ev("apply", "timeout"), true, "apply", "timeout"},
		{ev("poweroff", "error"), true, "apply", "other"},
		{ev("shutdown_revert", "panic"), true, "revert", "panic"},
		{ev("startup_sweep", "error"), true, "revert", "other"},
	}
	for i, tt := range tests {
		f, ok := actionFailure(tt.ev)
		if ok != tt.ok || f.Phase != tt.phase || f.Kind != tt.kind || (ok && f.Level != config.LevelThrottle) {
			t.Errorf("%d: actionFailure = %+v, %v", i, f, ok)
		}
	}
}

func TestRealClock(t *testing.T) {
	c := realClock{}
	tk := c.NewTicker(time.Millisecond)
	<-tk.C()
	tk.Stop()
	tm := c.NewTimer(time.Millisecond)
	<-tm.C()
	if tm.Stop() || c.Now().IsZero() {
		t.Error("real timer")
	}
}
