package executortest_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/executor"
	"github.com/abipster/astral-sentinel-daemon/internal/core/executor/executortest"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

var (
	_ executor.Clock      = (*executortest.Clock)(nil)
	_ executor.Emitter    = (*executortest.Recorder)(nil)
	_ executor.Action     = (*executortest.Action)(nil)
	_ executor.LiveReader = executortest.LiveFunc(nil)
)

func fired(tm executor.Timer) bool {
	select {
	case <-tm.C():
		return true
	default:
		return false
	}
}

func TestClock_FiresDueTimersAndStops(t *testing.T) {
	c := executortest.NewClock(t0)
	now := c.NewTimer(0)
	if !fired(now) {
		t.Error("a zero timer did not fire at once")
	}
	late := c.NewTimer(2 * time.Second)
	early := c.NewTimer(time.Second)
	stopped := c.NewTimer(time.Second)
	if !stopped.Stop() || stopped.Stop() {
		t.Error("Stop did not report a pending timer once")
	}
	if !c.WaitPending(2, time.Second) || c.Pending() != 2 {
		t.Fatalf("pending = %d, want 2", c.Pending())
	}
	c.Advance(time.Second)
	if !fired(early) || fired(late) || fired(stopped) {
		t.Error("wrong timers fired at 1s")
	}
	if !c.Now().Equal(t0.Add(time.Second)) {
		t.Errorf("Now = %v", c.Now())
	}
	c.Advance(time.Second)
	if !fired(late) || late.Stop() {
		t.Error("the 2s timer did not fire, or Stop after firing returned true")
	}
	if c.WaitPending(1, 5*time.Millisecond) {
		t.Error("WaitPending held with no timer")
	}
}

func TestRecorder_FiltersAndWaitsByPhase(t *testing.T) {
	var r executortest.Recorder
	r.Emit(plugin.Event{Fields: map[string]string{executor.FieldPhase: "apply"}})
	r.Emit(plugin.Event{Fields: map[string]string{executor.FieldPhase: "revert"}})
	if len(r.Events()) != 2 || len(r.Phase(executor.PhaseApply)) != 1 {
		t.Fatalf("events = %+v", r.Events())
	}
	if !r.WaitPhase(executor.PhaseRevert, 1, time.Second) || r.WaitPhase(executor.PhasePoweroff, 1, 5*time.Millisecond) {
		t.Error("WaitPhase")
	}
}

func TestAction_DefaultsAndFuncs(t *testing.T) {
	log := &executortest.Log{}
	a := executortest.NewAction("a", log)
	ctx := context.Background()
	if res, err := a.Apply(ctx, plugin.Request{}); err != nil || string(res.Saved) != "a" {
		t.Errorf("Apply = %+v, %v", res, err)
	}
	if res, _ := a.Apply(ctx, plugin.Request{DryRun: true}); res.Saved != nil {
		t.Error("a dry run saved values")
	}
	if err := a.Revert(ctx, plugin.State("a")); err != nil {
		t.Error(err)
	}
	boom := errors.New("boom")
	a.ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) { return plugin.Result{}, boom }
	a.RevertFunc = func(context.Context, plugin.State) error { return boom }
	if _, err := a.Apply(ctx, plugin.Request{}); !errors.Is(err, boom) {
		t.Error("ApplyFunc not used")
	}
	if err := a.Revert(ctx, nil); !errors.Is(err, boom) {
		t.Error("RevertFunc not used")
	}
	if want := []string{"apply:a", "apply:a", "revert:a", "apply:a", "revert:a"}; !slices.Equal(log.Ops(), want) {
		t.Errorf("ops = %v", log.Ops())
	}
	if !log.WaitCalls(5, time.Second) || log.WaitCalls(6, 5*time.Millisecond) {
		t.Error("WaitCalls")
	}
	src := executortest.Source(map[config.LevelName][]*executortest.Action{config.LevelWarn: {a}})
	if got := src(config.LevelWarn); len(got) != 1 || got[0].Name() != "a" || len(src(config.LevelPause)) != 0 {
		t.Errorf("Source = %v", got)
	}
}

func TestEngineLiveAndReadings(t *testing.T) {
	e := &executortest.Engine{CancelErr: errors.New("busy")}
	if err := e.Cancel(t0); err == nil {
		t.Error("CancelErr not returned")
	}
	if err := e.CountdownEnded(t0, "recovered"); err != nil {
		t.Error(err)
	}
	if len(e.Cancels()) != 1 || !e.WaitEnded(1, time.Second) || e.EndedCalls()[0].Reason != "recovered" {
		t.Errorf("engine calls = %v %v", e.Cancels(), e.EndedCalls())
	}
	r := executortest.PinReadings(9.0, t0)
	live := executortest.LiveFunc(func(context.Context) (policy.Readings, error) { return r, nil })
	got, err := live.ReadLive(context.Background())
	if err != nil || len(got) != 6 || got[plugin.PinCurrent(6)].Value != 9.0 {
		t.Errorf("ReadLive = %v, %v", got, err)
	}
}
