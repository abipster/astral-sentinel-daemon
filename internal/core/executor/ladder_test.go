package executor_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/executor"
	"github.com/abipster/astral-sentinel-daemon/internal/core/executor/executortest"
	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// Scenario: Escalation applies the level's actions in order.
func TestLadder_EscalationAppliesLevelActionsInOrder(t *testing.T) {
	h := newHarness(t, map[config.LevelName][]string{config.LevelThrottle: {"a1", "a2"}})
	h.start()
	h.ex.Submit(policy.LevelChanged{
		At: t0, From: policy.LevelOK, To: config.LevelThrottle, Direction: policy.Escalate,
		Rule:   &policy.RuleRef{Index: 1, Metric: policy.MetricPinCurrentMax, Above: 9.0, Level: config.LevelThrottle},
		Metric: policy.MetricPinCurrentMax, Value: 9.1,
	})
	h.waitApplied(config.LevelThrottle)

	calls := h.log.Calls()
	wantOps(t, h.log.Ops(), []string{"apply:a1", "apply:a2"})
	for _, c := range calls {
		if c.Req.Level != 2 || c.Req.LevelName != "throttle" || c.Req.DryRun {
			t.Errorf("%s got %+v, want Level 2 throttle, DryRun false", c.Action, c.Req)
		}
		if c.Req.Reason == "" {
			t.Errorf("%s got no Reason", c.Action)
		}
	}
	evs := h.rec.Phase(executor.PhaseApply)
	if len(evs) != 2 {
		t.Fatalf("apply events = %d, want 2", len(evs))
	}
	for i, name := range []string{"a1", "a2"} {
		ev := evs[i]
		if ev.Kind != plugin.EventActionResult || ev.Fields[executor.FieldAction] != name ||
			ev.Fields[executor.FieldStatus] != "ok" || ev.Fields[executor.FieldDryRun] != "false" ||
			ev.Level != 2 || ev.LevelName != "throttle" {
			t.Errorf("event %d = %+v", i, ev)
		}
	}
	st := h.ex.Status()
	if st.DesiredLevel != config.LevelThrottle || len(st.Applied) != 2 || st.Counters.Applies != 2 {
		t.Errorf("status = %+v", st)
	}
}

// Scenario: Levels skipped by a fast path are applied together, in order.
func TestLadder_SkippedLevelsAreAppliedInOrder(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.level(policy.LevelOK, config.LevelLockClocks)
	h.waitApplied(config.LevelLockClocks)
	wantOps(t, h.log.Ops(), []string{"apply:w1", "apply:w2", "apply:t1", "apply:t2", "apply:l1", "apply:l2"})
	for _, c := range h.log.Calls() {
		if want := map[string]int{"w": 1, "t": 2, "l": 3}[c.Action[:1]]; c.Req.Level != want {
			t.Errorf("%s applied at level %d, want %d", c.Action, c.Req.Level, want)
		}
	}
}

// Scenario: Recovery restores saved values in reverse order.
func TestLadder_RecoveryRestoresSavedValuesInReverseOrder(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.level(policy.LevelOK, config.LevelLockClocks)
	h.waitApplied(config.LevelLockClocks)
	h.level(config.LevelLockClocks, config.LevelWarn)
	h.waitApplied(config.LevelWarn)

	var reverts []string
	for _, c := range h.log.Calls() {
		if c.Op == "revert" {
			reverts = append(reverts, c.Action)
			if string(c.Saved) != c.Action {
				t.Errorf("%s reverted with %q, want its own Saved", c.Action, c.Saved)
			}
		}
	}
	wantOps(t, reverts, []string{"l2", "l1", "t2", "t1"})
	st := h.ex.Status()
	if len(st.Applied) != 2 || st.Applied[0].Action != "w1" || st.Applied[1].Action != "w2" {
		t.Errorf("applied = %+v, want the warn actions", st.Applied)
	}
}

// Scenario: Recovery to ok reverts everything.
func TestLadder_RecoveryToOKRevertsEverything(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.level(policy.LevelOK, config.LevelThrottle)
	h.waitApplied(config.LevelThrottle)
	h.level(config.LevelThrottle, policy.LevelOK)
	h.waitApplied(policy.LevelOK)

	reverts := h.opsOf("revert")
	wantOps(t, reverts, []string{"t2", "t1", "w2", "w1"})
	st := h.ex.Status()
	if len(st.Applied) != 0 || st.Counters.Reverts != 4 {
		t.Errorf("status = %+v, want nothing applied and 4 reverts", st)
	}
	if got := len(h.rec.Phase(executor.PhaseRevert)); got != 4 {
		t.Errorf("revert events = %d, want 4", got)
	}
}

// Scenario: Dry-run never applies for real.
func TestLadder_DryRunNeverAppliesForReal(t *testing.T) {
	h := newHarness(t, ladder())
	h.opt.DryRun = true
	h.start()
	h.level(policy.LevelOK, config.LevelThrottle)
	h.waitApplied(config.LevelThrottle)
	if st := h.ex.Status(); len(st.Applied) != 0 || !st.DryRun {
		t.Errorf("dry run stored %+v", st)
	}
	h.level(config.LevelThrottle, policy.LevelOK)
	h.waitApplied(policy.LevelOK)

	for _, c := range h.log.Calls() {
		if c.Op != "apply" || !c.Req.DryRun {
			t.Errorf("call %+v, want only applies with DryRun", c)
		}
	}
	would := h.rec.Phase(executor.PhaseRevert)
	if len(would) != 4 {
		t.Fatalf("would-revert events = %d, want 4", len(would))
	}
	for _, ev := range would {
		if ev.Fields[executor.FieldStatus] != "skipped" || ev.Fields[executor.FieldDryRun] != "true" {
			t.Errorf("would-revert event = %+v", ev)
		}
	}
}

// Scenario: A failing action does not stop the others.
func TestLadder_FailingActionDoesNotStopTheOthers(t *testing.T) {
	h := newHarness(t, ladder())
	h.act("t1").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		return plugin.Result{}, errors.New("t1 broke")
	}
	h.start()
	h.level(policy.LevelOK, config.LevelLockClocks)
	h.waitApplied(config.LevelLockClocks)

	wantOps(t, h.opsOf("apply"), []string{"w1", "w2", "t1", "t2", "l1", "l2"})
	var failed []string
	for _, ev := range h.rec.Phase(executor.PhaseApply) {
		if ev.Fields[executor.FieldStatus] == "error" {
			failed = append(failed, ev.Fields[executor.FieldAction])
			if ev.Fields[executor.FieldError] != "t1 broke" {
				t.Errorf("error field = %q", ev.Fields[executor.FieldError])
			}
		}
	}
	wantOps(t, failed, []string{"t1"})
	st := h.ex.Status()
	if st.Counters.Failures != 1 || slices.ContainsFunc(st.Applied, func(a executor.AppliedAction) bool { return a.Action == "t1" }) {
		t.Errorf("status = %+v, want t1 failed and not applied", st)
	}
}

// A failed Apply that saved values is kept and reverted with them.
func TestLadder_FailedApplyWithSavedIsKept(t *testing.T) {
	h := newHarness(t, map[config.LevelName][]string{config.LevelWarn: {"half"}})
	h.act("half").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		return plugin.Result{Saved: plugin.State("before")}, errors.New("half done")
	}
	h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	h.waitApplied(config.LevelWarn)
	h.level(config.LevelWarn, policy.LevelOK)
	h.waitApplied(policy.LevelOK)
	calls := h.log.Calls()
	if len(calls) != 2 || calls[1].Op != "revert" || string(calls[1].Saved) != "before" {
		t.Fatalf("calls = %+v, want a revert with the saved value", calls)
	}
}

// Scenario: A hung action times out and is reported.
func TestLadder_HungActionTimesOutAndIsRevertedWithNil(t *testing.T) {
	h := newHarness(t, map[config.LevelName][]string{config.LevelThrottle: {"hung", "next"}})
	h.act("hung").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		return plugin.Result{}, host.ErrTimeout // what the host handle returns
	}
	h.start()
	h.level(policy.LevelOK, config.LevelThrottle)
	h.waitApplied(config.LevelThrottle)

	evs := h.rec.Phase(executor.PhaseApply)
	if len(evs) != 2 || evs[0].Fields[executor.FieldStatus] != "timeout" || evs[1].Fields[executor.FieldStatus] != "ok" {
		t.Fatalf("apply events = %+v", evs)
	}
	if st := h.ex.Status(); len(st.Applied) != 2 || !st.Applied[0].Uncertain {
		t.Fatalf("applied = %+v, want hung kept as uncertain", st.Applied)
	}
	h.level(config.LevelThrottle, policy.LevelOK)
	h.waitApplied(policy.LevelOK)
	for _, c := range h.log.Calls() {
		if c.Op == "revert" && c.Action == "hung" && c.Saved != nil {
			t.Errorf("hung reverted with %q, want nil", c.Saved)
		}
	}
	wantOps(t, h.opsOf("revert"), []string{"next", "hung"})
}

// Scenario: A panicking action is contained.
func TestLadder_PanickingActionIsContained(t *testing.T) {
	h := newHarness(t, map[config.LevelName][]string{config.LevelWarn: {"hostpanic", "rawpanic", "fine"}})
	h.act("hostpanic").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		return plugin.Result{}, host.ErrPanic
	}
	h.act("rawpanic").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		panic("boom")
	}
	h.act("rawpanic").RevertFunc = func(context.Context, plugin.State) error { panic("boom") }
	h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	h.waitApplied(config.LevelWarn)
	evs := h.rec.Phase(executor.PhaseApply)
	got := []string{}
	for _, ev := range evs {
		got = append(got, ev.Fields[executor.FieldStatus])
	}
	wantOps(t, got, []string{"panic", "panic", "ok"})

	h.level(config.LevelWarn, policy.LevelOK)
	h.waitApplied(policy.LevelOK)
	var revertStatus []string
	for _, ev := range h.rec.Phase(executor.PhaseRevert) {
		revertStatus = append(revertStatus, ev.Fields[executor.FieldAction]+":"+ev.Fields[executor.FieldStatus])
	}
	wantOps(t, revertStatus, []string{"fine:ok", "rawpanic:panic", "hostpanic:ok"})
}

// Scenario: Submit never blocks (Rule 1).
func TestSubmit_NeverBlocks(t *testing.T) {
	h := newHarness(t, ladder())
	entered, release := make(chan struct{}), make(chan struct{})
	h.act("w1").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		close(entered)
		<-release
		return plugin.Result{Saved: plugin.State("w1")}, nil
	}
	h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	<-entered

	levels := []config.LevelName{policy.LevelOK, config.LevelWarn, config.LevelPause, config.LevelThrottle}
	var slowest time.Duration
	for i := range 10000 {
		to := levels[i%len(levels)]
		if i == 9999 {
			to = config.LevelLockClocks
		}
		start := time.Now()
		h.ex.Submit(policy.LevelChanged{At: t0, From: config.LevelWarn, To: to, Direction: policy.Escalate})
		slowest = max(slowest, time.Since(start))
	}
	if slowest > 50*time.Millisecond {
		t.Errorf("slowest Submit took %v", slowest)
	}
	close(release)
	h.waitApplied(config.LevelLockClocks)
	if st := h.ex.Status(); st.DesiredLevel != config.LevelLockClocks {
		t.Errorf("desired = %s", st.DesiredLevel)
	}
}

// Scenario: A lost event is corrected by the next one.
func TestLadder_LostEventIsCorrectedByTheNext(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.level(policy.LevelOK, config.LevelThrottle)
	h.waitApplied(config.LevelThrottle)
	h.level(config.LevelPause, config.LevelWarn) // From is wrong: an event was lost
	h.waitApplied(config.LevelWarn)
	wantOps(t, h.opsOf("revert"), []string{"t2", "t1"})
}

// Scenario: Poweroff level has no ladder step.
func TestLadder_PoweroffLevelHasNoLadderStep(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.level(policy.LevelOK, config.LevelPause)
	h.waitApplied(config.LevelPause)
	h.level(config.LevelPause, config.LevelPoweroff)
	h.waitStatus("desired poweroff", func(s executor.Status) bool { return s.DesiredLevel == config.LevelPoweroff })
	settle()
	if n := h.poweroffCalls(); n != 0 {
		t.Fatalf("poweroff action called %d times before any countdown", n)
	}
	if st := h.ex.Status(); st.AppliedLevel != config.LevelPause {
		t.Errorf("applied = %s, want pause", st.AppliedLevel)
	}
}

// Reaching poweroff from ok applies the levels up to pause.
func TestLadder_PoweroffFromOKAppliesUpToPause(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.level(policy.LevelOK, config.LevelPoweroff)
	h.waitApplied(config.LevelPause)
	wantOps(t, h.opsOf("apply"), []string{"w1", "w2", "t1", "t2", "l1", "l2", "p1", "p2"})
}

// A level change to a name that is no level is ignored.
func TestSubmit_IgnoresUnknownLevelAndOtherEvents(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	h.waitApplied(config.LevelWarn)
	h.ex.Submit(policy.LevelChanged{At: t0, From: config.LevelWarn, To: "nonsense"})
	h.ex.Submit(policy.Recovered{At: t0})
	h.ex.Submit(policy.SignalLost{At: t0})
	settle()
	if st := h.ex.Status(); st.DesiredLevel != config.LevelWarn || len(h.opsOf("revert")) != 0 {
		t.Errorf("status = %+v, want warn kept", st)
	}
}

// timedOut makes the action's Apply time out like the host handle's: busy,
// with the real Saved values arriving later.
func timedOut(a *executortest.Action) {
	a.ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		a.SetBusy(true)
		return plugin.Result{}, host.ErrTimeout
	}
}

// savedOf returns the Saved values of the recorded revert calls of name.
func (h *harness) revertSaved(name string) []string {
	var out []string
	for _, c := range h.log.Calls() {
		if c.Op == "revert" && c.Action == name {
			out = append(out, string(c.Saved))
		}
	}
	return out
}

// A slow but successful change is reverted with its real saved value (Rule 5).
func TestLadder_TimedOutApplyIsRevertedWithItsLateSaved(t *testing.T) {
	h := newHarness(t, map[config.LevelName][]string{config.LevelThrottle: {"slow"}})
	timedOut(h.act("slow"))
	h.start()
	h.level(policy.LevelOK, config.LevelThrottle)
	h.waitApplied(config.LevelThrottle)
	h.act("slow").Land(plugin.State("original"))

	h.level(config.LevelThrottle, policy.LevelOK)
	h.waitApplied(policy.LevelOK)
	wantOps(t, h.revertSaved("slow"), []string{"original"})
}

// Several late values are reverted newest first, so the oldest is last.
func TestLadder_SeveralLateValuesRevertNewestFirst(t *testing.T) {
	h := newHarness(t, map[config.LevelName][]string{config.LevelWarn: {"slow"}})
	timedOut(h.act("slow"))
	h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	h.waitApplied(config.LevelWarn)
	h.act("slow").Land(plugin.State("first"))
	h.act("slow").Land(plugin.State("second"))
	h.level(config.LevelWarn, policy.LevelOK)
	h.waitApplied(policy.LevelOK)
	wantOps(t, h.revertSaved("slow"), []string{"second", "first"})
}

// A late call that saved nothing is reverted with nil.
func TestLadder_LateWithoutSavedRevertsWithNil(t *testing.T) {
	h := newHarness(t, map[config.LevelName][]string{config.LevelWarn: {"slow"}})
	timedOut(h.act("slow"))
	h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	h.waitApplied(config.LevelWarn)
	h.act("slow").Land(nil)
	h.level(config.LevelWarn, policy.LevelOK)
	h.waitApplied(policy.LevelOK)
	if got := h.log.Calls(); got[len(got)-1].Op != "revert" || got[len(got)-1].Saved != nil {
		t.Errorf("calls = %+v, want a last revert with nil", got)
	}
}

// While the late result is missing the revert is not made, the ladder goes
// on, and the entry stays marked until the result arrives.
func TestLadder_BusyActionKeepsItsRevertUntilTheResultArrives(t *testing.T) {
	h := newHarness(t, map[config.LevelName][]string{config.LevelWarn: {"slow", "next"}})
	timedOut(h.act("slow"))
	h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	h.waitApplied(config.LevelWarn)

	h.level(config.LevelWarn, policy.LevelOK)
	h.waitApplied(policy.LevelOK) // not blocked by the busy action
	wantOps(t, h.opsOf("revert"), []string{"next"})
	if st := h.ex.Status(); len(st.Applied) != 1 || st.Applied[0].Action != "slow" || !st.Applied[0].Uncertain {
		t.Fatalf("applied = %+v, want slow kept as uncertain", st.Applied)
	}

	h.act("slow").Land(plugin.State("original"))
	h.level(policy.LevelOK, config.LevelWarn) // the next wake retries it
	h.waitApplied(config.LevelWarn)
	h.waitStatus("the late revert", func(executor.Status) bool { return len(h.revertSaved("slow")) == 1 })
	wantOps(t, h.revertSaved("slow"), []string{"original"})
}

// ErrBusy from Apply is a failure, and nothing is kept for it.
func TestLadder_BusyApplyIsNotSuccess(t *testing.T) {
	h := newHarness(t, map[config.LevelName][]string{config.LevelWarn: {"a"}})
	h.act("a").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		return plugin.Result{}, host.ErrBusy
	}
	h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	h.waitApplied(config.LevelWarn)
	evs := h.rec.Phase(executor.PhaseApply)
	if len(evs) != 1 || evs[0].Fields[executor.FieldStatus] != "error" {
		t.Fatalf("apply events = %+v, want one error", evs)
	}
	if st := h.ex.Status(); len(st.Applied) != 0 || st.Counters.Applies != 0 || st.Counters.Failures != 1 {
		t.Errorf("status = %+v", st)
	}
}

// ErrBusy from Revert does not drop the entry: it is retried.
func TestLadder_BusyRevertIsRetried(t *testing.T) {
	h := newHarness(t, map[config.LevelName][]string{config.LevelWarn: {"a"}})
	var mu sync.Mutex
	busy := true
	h.act("a").RevertFunc = func(context.Context, plugin.State) error {
		mu.Lock()
		defer mu.Unlock()
		if busy {
			return host.ErrBusy
		}
		return nil
	}
	h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	h.waitApplied(config.LevelWarn)
	h.level(config.LevelWarn, policy.LevelOK)
	h.waitApplied(policy.LevelOK)
	if st := h.ex.Status(); len(st.Applied) != 1 || st.Counters.Reverts != 0 {
		t.Fatalf("status = %+v, want the revert kept and not counted", st)
	}
	mu.Lock()
	busy = false
	mu.Unlock()
	h.level(policy.LevelOK, config.LevelWarn)
	h.waitStatus("the retried revert", func(s executor.Status) bool { return s.Counters.Reverts == 1 })
	wantOps(t, h.revertSaved("a"), []string{"a", "a"})
}

// Shutdown waits, bounded by its context, for a busy action's result, then
// reverts with it.
func TestShutdown_WaitsForTheLateResult(t *testing.T) {
	h := newHarness(t, map[config.LevelName][]string{config.LevelWarn: {"slow"}})
	timedOut(h.act("slow"))
	ex := h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	h.waitApplied(config.LevelWarn)
	go func() {
		time.Sleep(30 * time.Millisecond)
		h.act("slow").Land(plugin.State("original"))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if err := ex.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	wantOps(t, h.revertSaved("slow"), []string{"original"})
}

func TestShutdown_BusyActionIsBoundedByTheContext(t *testing.T) {
	h := newHarness(t, map[config.LevelName][]string{config.LevelWarn: {"slow"}})
	timedOut(h.act("slow"))
	ex := h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	h.waitApplied(config.LevelWarn)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := ex.Shutdown(ctx); !errors.Is(err, host.ErrBusy) {
		t.Fatalf("Shutdown = %v, want ErrBusy", err)
	}
	if got := h.opsOf("revert"); len(got) != 0 {
		t.Errorf("reverts = %v, want none for a busy action", got)
	}
}
