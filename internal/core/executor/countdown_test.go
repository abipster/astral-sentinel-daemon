package executor_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/executor"
	"github.com/abipster/astral-sentinel-daemon/internal/core/executor/executortest"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// liveAt makes the live reader return the six pins at amps, read now.
func (h *harness) liveAt(amps float64) {
	h.setLive(func(context.Context) (policy.Readings, error) {
		return executortest.PinReadings(amps, h.clock.Now()), nil
	})
}

// expire advances the fake clock by d once the countdown timer exists.
func (h *harness) expire(d time.Duration) {
	h.t.Helper()
	if !h.clock.WaitPending(1, wait) {
		h.t.Fatal("no countdown timer")
	}
	h.clock.Advance(d)
}

// waitAborted waits for countdown_aborted and returns its reason.
func (h *harness) waitAborted() string {
	h.t.Helper()
	h.waitPhase(executor.PhaseCountdownAborted, 1)
	return h.rec.Phase(executor.PhaseCountdownAborted)[0].Fields[executor.FieldReason]
}

// Scenario: Countdown expiry, final check, power off (armed).
func TestCountdown_ExpiryFinalCheckPowerOffArmed(t *testing.T) {
	h := newHarness(t, ladder())
	sawPoweroffEvent := false
	h.act("off").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		sawPoweroffEvent = len(h.rec.Phase(executor.PhasePoweroff)) == 1
		return plugin.Result{Summary: "powering off"}, nil
	}
	h.start()
	h.poweroffStart(60*time.Second, true, false)
	if got := phases(h.rec.Events()); len(got) != 1 || got[0] != "countdown_started" {
		t.Fatalf("events after start = %v, want countdown_started", got)
	}
	if st := h.ex.Status(); st.Countdown.State != executor.CountdownCounting || !st.Countdown.Deadline.Equal(t0.Add(time.Minute)) {
		t.Fatalf("countdown = %+v", st.Countdown)
	}
	h.expire(59 * time.Second)
	settle()
	if n := len(h.rec.Phase(executor.PhaseFinalCheck)); n != 0 {
		t.Fatal("final check ran before the deadline")
	}
	h.clock.Advance(time.Second)
	h.waitPhase(executor.PhasePoweroff, 2)

	wantOps(t, phases(h.rec.Events()), []string{"countdown_started", "final_check", "poweroff", "poweroff"})
	calls := h.log.Calls()
	if len(calls) != 1 || calls[0].Req.DryRun || calls[0].Req.Level != 5 || calls[0].Req.LevelName != "poweroff" {
		t.Fatalf("calls = %+v, want one armed power-off", calls)
	}
	if !sawPoweroffEvent {
		t.Error("the poweroff event was not emitted before Apply (Rule 3)")
	}
	h.waitStatus("done", func(s executor.Status) bool { return s.Countdown.State == executor.CountdownDone })
	if st := h.ex.Status(); !st.PoweroffIssued {
		t.Error("PoweroffIssued is false after a real power-off")
	}
	if err := h.ex.Cancel(h.clock.Now()); !errors.Is(err, executor.ErrTooLate) {
		t.Errorf("Cancel after power-off = %v, want ErrTooLate", err)
	}
	h.poweroffStart(time.Minute, true, false) // a host going down starts no new countdown
	if n := len(h.rec.Phase(executor.PhaseCountdownStarted)); n != 1 {
		t.Errorf("countdowns started = %d, want 1", n)
	}
}

// Scenario: Hard-trip countdown.
func TestCountdown_HardTripFiresAtItsDeadline(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.poweroffStart(10*time.Second, true, true)
	h.expire(9 * time.Second)
	settle()
	if h.poweroffCalls() != 0 {
		t.Fatal("power-off before the hard-trip deadline")
	}
	h.clock.Advance(time.Second)
	if !h.log.WaitCalls(1, wait) {
		t.Fatal("no power-off at At + 10s")
	}
	if st := h.ex.Status(); !st.Countdown.HardTrip {
		t.Errorf("countdown = %+v, want HardTrip", st.Countdown)
	}
}

// A queue delay shortens the wait: the deadline is the engine's At plus the
// countdown.
func TestCountdown_DeadlineCountsFromTheEnginesTime(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.ex.Submit(policy.PoweroffStart{At: t0.Add(-time.Minute), Countdown: time.Minute, Armed: true})
	if !h.log.WaitCalls(1, wait) {
		t.Fatal("an overdue countdown did not fire at once")
	}
}

// Scenario: Unarmed power-off is log only.
func TestCountdown_UnarmedIsLogOnly(t *testing.T) {
	for _, tc := range []struct {
		name   string
		armed  bool
		dryRun bool
	}{{"unarmed", false, false}, {"executor dry run", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, ladder())
			h.opt.DryRun = tc.dryRun
			h.start()
			h.poweroffStart(time.Minute, tc.armed, false)
			h.expire(time.Minute)
			if !h.log.WaitCalls(1, wait) {
				t.Fatal("no dry power-off")
			}
			if c := h.log.Calls()[0]; !c.Req.DryRun {
				t.Errorf("power-off got DryRun false")
			}
			h.waitStatus("done", func(s executor.Status) bool { return s.Countdown.State == executor.CountdownDone })
			if h.ex.Status().PoweroffIssued {
				t.Error("PoweroffIssued after a dry run")
			}
			for _, ev := range h.rec.Events() {
				if ev.Fields[executor.FieldDryRun] != "true" {
					t.Errorf("event %v has dry_run %q", ev.Fields, ev.Fields[executor.FieldDryRun])
				}
			}
			// After a dry run the engine's abort clears the countdown and
			// a new one can start.
			h.ex.Submit(policy.PoweroffAbort{At: h.clock.Now(), Reason: policy.ReasonRecovered})
			h.poweroffStart(time.Minute, tc.armed, false)
			if n := len(h.rec.Phase(executor.PhaseCountdownStarted)); n != 2 {
				t.Errorf("countdowns started = %d, want 2", n)
			}
		})
	}
}

// Scenario: Cancel stops the countdown.
func TestCancel_StopsTheCountdown(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.poweroffStart(time.Minute, true, false)
	now := h.clock.Now()
	if err := h.ex.Cancel(now); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(2 * time.Minute)
	settle()
	if h.poweroffCalls() != 0 {
		t.Fatal("power-off after cancel")
	}
	if got := h.eng.Cancels(); len(got) != 1 || !got[0].Equal(now) {
		t.Errorf("CancelEngine calls = %v, want one at %v", got, now)
	}
	if n := len(h.rec.Phase(executor.PhaseCountdownCancelled)); n != 1 {
		t.Errorf("countdown_cancelled events = %d, want 1", n)
	}
	if err := h.ex.Cancel(now); !errors.Is(err, executor.ErrNoCountdown) {
		t.Errorf("second Cancel = %v, want ErrNoCountdown", err)
	}
	if st := h.ex.Status(); st.Countdown.State != executor.CountdownIdle || st.Counters.CountdownsCancelled != 1 {
		t.Errorf("status = %+v", st)
	}
}

// The countdown stays stopped when the engine call fails.
func TestCancel_EngineFailureStillStops(t *testing.T) {
	h := newHarness(t, ladder())
	h.eng.CancelErr = errors.New("engine busy")
	h.start()
	h.poweroffStart(time.Minute, true, false)
	if err := h.ex.Cancel(h.clock.Now()); err == nil {
		t.Fatal("Cancel hid the engine error")
	}
	h.clock.Advance(2 * time.Minute)
	settle()
	if h.poweroffCalls() != 0 || h.ex.Status().Countdown.State != executor.CountdownIdle {
		t.Fatal("the countdown went on after a failed engine cancel")
	}
	if ev := h.rec.Phase(executor.PhaseCountdownCancelled); len(ev) != 1 || ev[0].Fields[executor.FieldStatus] != "error" {
		t.Errorf("cancelled events = %+v", ev)
	}
}

// Scenario: Cancel wins over a final check in progress.
func TestCancel_WinsOverFinalCheckInProgress(t *testing.T) {
	h := newHarness(t, ladder())
	entered, release := make(chan struct{}), make(chan struct{})
	h.setLive(func(context.Context) (policy.Readings, error) {
		close(entered)
		<-release
		return executortest.PinReadings(12.5, h.clock.Now()), nil
	})
	h.start()
	h.poweroffStart(time.Minute, true, false)
	h.expire(time.Minute)
	<-entered
	if err := h.ex.Cancel(h.clock.Now()); err != nil {
		t.Fatal(err)
	}
	close(release)
	settle()
	if h.poweroffCalls() != 0 {
		t.Fatal("power-off after a cancel during the final check")
	}
}

// Scenario: Cancel is too late once firing.
func TestCancel_TooLateOnceFiring(t *testing.T) {
	h := newHarness(t, ladder())
	entered, release := make(chan struct{}), make(chan struct{})
	h.act("off").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		close(entered)
		<-release
		return plugin.Result{}, nil
	}
	h.start()
	h.poweroffStart(time.Minute, true, false)
	h.expire(time.Minute)
	<-entered
	if err := h.ex.Cancel(h.clock.Now()); !errors.Is(err, executor.ErrTooLate) {
		t.Errorf("Cancel while firing = %v, want ErrTooLate", err)
	}
	if st := h.ex.Status(); st.Countdown.State != executor.CountdownFiring {
		t.Errorf("state = %s, want firing", st.Countdown.State)
	}
	close(release)
}

// Scenario: Abort on recovery, and Scenario: Abort on signal loss (Rule 2).
func TestCountdown_AbortOnRecoveryOrSignalLoss(t *testing.T) {
	tests := []struct {
		name   string
		submit func(h *harness)
		reason string
	}{
		{"PoweroffAbort recovered", func(h *harness) {
			h.ex.Submit(policy.PoweroffAbort{At: h.clock.Now(), Reason: policy.ReasonRecovered})
		}, policy.ReasonRecovered},
		{"PoweroffAbort signal_lost", func(h *harness) {
			h.ex.Submit(policy.PoweroffAbort{At: h.clock.Now(), Reason: policy.ReasonSignalLost})
		}, policy.ReasonSignalLost},
		{"LevelChanged to pause", func(h *harness) {
			h.level(config.LevelPoweroff, config.LevelPause)
		}, executor.ReasonLevelChanged},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, ladder())
			h.start()
			h.poweroffStart(time.Minute, true, false)
			tc.submit(h)
			if got := h.waitAborted(); got != tc.reason {
				t.Errorf("reason = %q, want %q", got, tc.reason)
			}
			if h.clock.Pending() != 0 {
				t.Error("the timer was not stopped")
			}
			h.clock.Advance(2 * time.Minute)
			settle()
			if h.poweroffCalls() != 0 {
				t.Fatal("power-off after an abort")
			}
			if len(h.eng.EndedCalls()) != 0 {
				t.Error("the engine was told about its own abort")
			}
		})
	}
}

// A second PoweroffStart that is not a hard trip is ignored while a
// countdown runs.
func TestCountdown_SecondStartIsIgnored(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.poweroffStart(time.Minute, true, false)
	h.poweroffStart(10*time.Second, true, false)
	if st := h.ex.Status(); st.Countdown.HardTrip || st.Countdown.Deadline != t0.Add(time.Minute) || st.Counters.CountdownsStarted != 1 {
		t.Errorf("status = %+v, want the first countdown kept", st)
	}
}

// Scenario: Final check with an unknown reading aborts (Rule 2).
func TestFinalCheck_UnknownReadingAborts(t *testing.T) {
	type liveFn = func(h *harness) func(ctx context.Context) (policy.Readings, error)
	high := func(_ *harness, at time.Time) policy.Readings { return executortest.PinReadings(12.5, at) }
	tests := []struct {
		name string
		live liveFn
		hang bool
	}{
		{"no pin metrics", func(*harness) func(context.Context) (policy.Readings, error) {
			return func(context.Context) (policy.Readings, error) {
				return policy.Readings{"gpu.power": {Value: 300, At: t0}}, nil
			}
		}, false},
		{"one pin missing", func(h *harness) func(context.Context) (policy.Readings, error) {
			return func(context.Context) (policy.Readings, error) {
				r := high(h, h.clock.Now())
				delete(r, plugin.PinCurrent(3))
				return r, nil
			}
		}, false},
		{"stale", func(h *harness) func(context.Context) (policy.Readings, error) {
			return func(context.Context) (policy.Readings, error) {
				return high(h, h.clock.Now().Add(-2*time.Second)), nil
			}
		}, false},
		{"read in the future", func(h *harness) func(context.Context) (policy.Readings, error) {
			return func(context.Context) (policy.Readings, error) {
				return high(h, h.clock.Now().Add(time.Second)), nil
			}
		}, false},
		{"NaN", func(h *harness) func(context.Context) (policy.Readings, error) {
			return func(context.Context) (policy.Readings, error) {
				r := high(h, h.clock.Now())
				r[plugin.PinCurrent(1)] = policy.Reading{Value: math.NaN(), At: h.clock.Now()}
				return r, nil
			}
		}, false},
		{"error", func(*harness) func(context.Context) (policy.Readings, error) {
			return func(context.Context) (policy.Readings, error) { return nil, errors.New("read failed") }
		}, false},
		{"panic", func(*harness) func(context.Context) (policy.Readings, error) {
			return func(context.Context) (policy.Readings, error) { panic("boom") }
		}, false},
		{"hangs past FinalCheckTimeout", func(h *harness) func(context.Context) (policy.Readings, error) {
			return func(ctx context.Context) (policy.Readings, error) {
				<-ctx.Done()
				return high(h, h.clock.Now()), nil
			}
		}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, ladder())
			h.setLive(tc.live(h))
			h.start()
			h.poweroffStart(time.Minute, true, false)
			h.expire(time.Minute)
			if tc.hang {
				h.waitPhase(executor.PhaseFinalCheck, 1)
				if !h.clock.WaitPending(1, wait) {
					t.Fatal("no final check timer")
				}
				h.clock.Advance(executor.DefaultFinalCheckTimeout)
			}
			if got := h.waitAborted(); got != policy.ReasonSignalLost {
				t.Errorf("reason = %q, want signal_lost", got)
			}
			settle()
			if h.poweroffCalls() != 0 {
				t.Fatal("power-off on an unknown reading")
			}
			if !h.eng.WaitEnded(1, wait) || h.eng.EndedCalls()[0].Reason != policy.ReasonSignalLost {
				t.Errorf("CountdownEnded calls = %+v, want one signal_lost", h.eng.EndedCalls())
			}
			if st := h.ex.Status(); st.Countdown.State != executor.CountdownIdle {
				t.Errorf("state = %s, want idle", st.Countdown.State)
			}
		})
	}
}

// Scenario: Final check below threshold aborts, and Scenario: Final check
// reads live data, not the last tick.
func TestFinalCheck_BelowThresholdAbortsRecovered(t *testing.T) {
	h := newHarness(t, ladder())
	h.liveAt(7.0) // the engine's last tick was above the threshold
	h.start()
	h.poweroffStart(time.Minute, true, false)
	h.expire(time.Minute)
	if got := h.waitAborted(); got != policy.ReasonRecovered {
		t.Errorf("reason = %q, want recovered", got)
	}
	settle()
	if h.poweroffCalls() != 0 {
		t.Fatal("power-off below the threshold")
	}
	if !h.eng.WaitEnded(1, wait) || h.eng.EndedCalls()[0].Reason != policy.ReasonRecovered {
		t.Errorf("CountdownEnded calls = %+v", h.eng.EndedCalls())
	}
}

// Scenario: Final check uses config thresholds (Rule 6).
func TestFinalCheck_UsesConfigThresholds(t *testing.T) {
	for _, tc := range []struct {
		amps float64
		fire bool
	}{{5.1, true}, {4.9, false}, {5.0, false}} {
		h := newHarness(t, ladder())
		h.cfg = testConfig(5.0)
		h.liveAt(tc.amps)
		h.start()
		h.poweroffStart(time.Minute, true, false)
		h.expire(time.Minute)
		h.waitPhase(executor.PhaseFinalCheck, 1)
		if tc.fire {
			if !h.log.WaitCalls(1, wait) {
				t.Errorf("%v A: no power-off above 5.0 A", tc.amps)
			}
			continue
		}
		h.waitAborted()
		if h.poweroffCalls() != 0 {
			t.Errorf("%v A: power-off at or below 5.0 A", tc.amps)
		}
	}
}

// A power-off rule with an and condition needs it known and above.
func TestFinalCheck_AndConditions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		power  *float64
		fire   bool
		reason string
	}{
		{"and metric unknown", nil, false, policy.ReasonSignalLost},
		{"and metric below", ptr(100), false, policy.ReasonRecovered},
		{"and metric above", ptr(300), true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, ladder())
			h.cfg.Rules = append(h.cfg.Rules[:4], config.Rule{
				Metric: policy.MetricPinCurrentMax, Above: 9.5, For: time.Second, Level: config.LevelPoweroff,
				And: []config.Condition{{Metric: "gpu.power", Above: 200}},
			})
			h.setLive(func(context.Context) (policy.Readings, error) {
				r := executortest.PinReadings(10, h.clock.Now())
				if tc.power != nil {
					r["gpu.power"] = policy.Reading{Value: *tc.power, At: h.clock.Now()}
				}
				return r, nil
			})
			h.start()
			h.poweroffStart(time.Minute, true, false)
			h.expire(time.Minute)
			if tc.fire {
				if !h.log.WaitCalls(1, wait) {
					t.Fatal("no power-off")
				}
				return
			}
			if got := h.waitAborted(); got != tc.reason {
				t.Errorf("reason = %q, want %q", got, tc.reason)
			}
		})
	}
}

func ptr(f float64) *float64 { return &f }

// Scenario: A cancel works while the ladder is stuck.
func TestCancel_WorksWhileTheLadderIsStuck(t *testing.T) {
	h := newHarness(t, ladder())
	entered, release := make(chan struct{}), make(chan struct{})
	h.act("p1").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		close(entered)
		<-release
		return plugin.Result{}, nil
	}
	defer close(release)
	h.start()
	h.level(policy.LevelOK, config.LevelPause)
	<-entered
	h.level(config.LevelPause, config.LevelPoweroff)
	h.poweroffStart(time.Minute, true, false)
	done := make(chan error, 1)
	go func() { done <- h.ex.Cancel(h.clock.Now()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(wait):
		t.Fatal("Cancel waited for the stuck ladder")
	}
	if st := h.ex.Status(); st.Countdown.State != executor.CountdownIdle {
		t.Errorf("state = %s, want idle", st.Countdown.State)
	}
}

// A failed power-off is reported once, not retried, and the engine is told
// the countdown ended.
func TestCountdown_PoweroffFailureEndsTheCountdown(t *testing.T) {
	h := newHarness(t, map[config.LevelName][]string{config.LevelPoweroff: {"off", "off2"}})
	h.act("off").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		return plugin.Result{}, errors.New("no permission")
	}
	h.act("off2").ApplyFunc = h.act("off").ApplyFunc
	h.start()
	h.poweroffStart(time.Minute, true, false)
	h.expire(time.Minute)
	if !h.eng.WaitEnded(1, wait) {
		t.Fatal("the engine was not told the power-off failed")
	}
	if got := h.eng.EndedCalls()[0].Reason; got != executor.ReasonPoweroffFailed {
		t.Errorf("reason = %q", got)
	}
	wantOps(t, h.opsOf("apply"), []string{"off", "off2"})
	if h.ex.Status().PoweroffIssued {
		t.Error("PoweroffIssued after a failed power-off")
	}
	// The engine's abort clears the done countdown.
	h.ex.Submit(policy.PoweroffAbort{At: h.clock.Now(), Reason: executor.ReasonPoweroffFailed})
	if st := h.ex.Status(); st.Countdown.State != executor.CountdownIdle {
		t.Errorf("state = %s, want idle", st.Countdown.State)
	}
}

// A panic in the countdown controller is contained and aborts the
// countdown.
func TestCountdown_ControllerPanicIsContained(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	// The countdown goroutine panics on the first ActionSource call. The
	// executor is rebuilt with a source that panics for poweroff.
	ex, err := executor.New(h.cfg, func() executor.Deps {
		d := h.deps()
		d.Actions = func(l config.LevelName) []executor.Action {
			if l == config.LevelPoweroff {
				panic("bad source")
			}
			return nil
		}
		return d
	}(), h.opt)
	if err != nil {
		t.Fatal(err)
	}
	h.ex = ex
	h.poweroffStart(time.Minute, true, false)
	h.expire(time.Minute)
	h.waitStatus("done", func(s executor.Status) bool { return s.Countdown.State == executor.CountdownDone })
}

// Cancel works after a dry-run or unarmed countdown ended: nothing was
// issued, so the user can still clear the engine's countdown.
func TestCancel_AfterDryRunCountdownEnded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		armed  bool
		dryRun bool
	}{{"unarmed", false, false}, {"executor dry run", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, ladder())
			h.opt.DryRun = tc.dryRun
			h.start()
			h.poweroffStart(time.Minute, tc.armed, false)
			h.expire(time.Minute)
			h.waitStatus("done", func(s executor.Status) bool { return s.Countdown.State == executor.CountdownDone })
			now := h.clock.Now()
			if err := h.ex.Cancel(now); err != nil {
				t.Fatalf("Cancel after a dry-run countdown = %v, want nil", err)
			}
			if got := h.eng.Cancels(); len(got) != 1 || !got[0].Equal(now) {
				t.Errorf("CancelEngine calls = %v, want one at %v", got, now)
			}
			if n := len(h.rec.Phase(executor.PhaseCountdownCancelled)); n != 1 {
				t.Errorf("countdown_cancelled events = %d, want 1", n)
			}
			if st := h.ex.Status(); st.Countdown.State != executor.CountdownIdle || st.Counters.CountdownsCancelled != 1 {
				t.Errorf("status = %+v", st)
			}
			if err := h.ex.Cancel(now); !errors.Is(err, executor.ErrNoCountdown) {
				t.Errorf("second Cancel = %v, want ErrNoCountdown", err)
			}
		})
	}
}

// Decision A: a hard-trip PoweroffStart that ends sooner shortens the
// running countdown, with its event first (Rule 3).
func TestCountdown_HardTripShortensTheRunningDeadline(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.poweroffStart(time.Minute, true, false)
	h.waitPhase(executor.PhaseCountdownStarted, 1)
	h.clock.Advance(20 * time.Second) // t0+20s
	h.poweroffStart(10*time.Second, true, true)
	h.waitPhase(executor.PhaseCountdownStarted, 2)
	st := h.ex.Status()
	if !st.Countdown.HardTrip || !st.Countdown.Deadline.Equal(t0.Add(30*time.Second)) ||
		st.Countdown.State != executor.CountdownCounting || st.Counters.CountdownsStarted != 1 {
		t.Fatalf("countdown = %+v, counters %+v, want counting to t0+30s as a hard trip", st.Countdown, st.Counters)
	}

	h.clock.Advance(9 * time.Second)
	settle()
	if h.poweroffCalls() != 0 {
		t.Fatal("power-off before the shortened deadline")
	}
	h.clock.Advance(time.Second)
	if !h.log.WaitCalls(1, wait) {
		t.Fatal("no power-off at the shortened deadline")
	}
	// The hard-trip event reached the outputs before the power-off.
	got := phases(h.rec.Events())
	if i := slices.Index(got, string(executor.PhaseCountdownStarted)); i != 0 ||
		slices.Index(got[1:], string(executor.PhaseCountdownStarted)) >= slices.Index(got[1:], string(executor.PhasePoweroff)) {
		t.Errorf("phases = %v, want both countdown_started before poweroff", got)
	}
	if n := len(h.rec.Phase(executor.PhaseCountdownAborted)); n != 0 {
		t.Errorf("countdown_aborted events = %d, want none", n)
	}
}

// A hard trip whose deadline is not earlier is ignored.
func TestCountdown_HardTripWithALaterDeadlineIsIgnored(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.poweroffStart(30*time.Second, true, false)
	h.waitPhase(executor.PhaseCountdownStarted, 1)
	h.clock.Advance(25 * time.Second)
	h.poweroffStart(10*time.Second, true, true) // ends at t0+35s, after t0+30s
	st := h.ex.Status()
	if st.Countdown.HardTrip || !st.Countdown.Deadline.Equal(t0.Add(30*time.Second)) {
		t.Fatalf("countdown = %+v, want the first deadline kept", st.Countdown)
	}
	if n := len(h.rec.Phase(executor.PhaseCountdownStarted)); n != 1 {
		t.Errorf("countdown_started events = %d, want 1", n)
	}
	h.clock.Advance(5 * time.Second)
	if !h.log.WaitCalls(1, wait) {
		t.Fatal("no power-off at the original deadline")
	}
}

// Cancel still works after a shortening, and the new timer is stopped.
func TestCancel_AfterShorteningStopsTheCountdown(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.poweroffStart(time.Minute, true, false)
	h.poweroffStart(10*time.Second, true, true)
	h.waitPhase(executor.PhaseCountdownStarted, 2)
	if err := h.ex.Cancel(h.clock.Now()); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(2 * time.Minute)
	settle()
	if h.poweroffCalls() != 0 {
		t.Fatal("power-off after cancel")
	}
	if h.clock.Pending() != 0 {
		t.Errorf("%d timers left", h.clock.Pending())
	}
	if st := h.ex.Status(); st.Countdown.State != executor.CountdownIdle || st.Counters.CountdownsCancelled != 1 {
		t.Errorf("status = %+v", st)
	}
}

// A hard trip whose deadline has already passed fires at once, and one that
// arrives after the timer fired changes nothing.
func TestCountdown_HardTripAlreadyDueFiresAtOnce(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.poweroffStart(time.Minute, true, false)
	h.waitPhase(executor.PhaseCountdownStarted, 1)
	h.ex.Submit(policy.PoweroffStart{At: t0.Add(-time.Minute), Countdown: 10 * time.Second, Armed: true, HardTrip: true})
	if !h.log.WaitCalls(1, wait) {
		t.Fatal("an overdue hard trip did not fire at once")
	}
	h.ex.Submit(policy.PoweroffStart{At: t0, Countdown: time.Second, Armed: true, HardTrip: true})
	settle()
	if h.poweroffCalls() != 1 {
		t.Errorf("power-off calls = %d, want 1", h.poweroffCalls())
	}
}
