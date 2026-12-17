package host_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// Close must not run while Handle is running (AST-12 review).

func TestHost_StopCancelsHandleBeforeClosingTheOutput(t *testing.T) {
	entered := make(chan struct{})
	o := &fakeOutput{handle: func(ctx context.Context, _ plugin.Event) error {
		close(entered)
		<-ctx.Done() // returns only when Stop gives up and cancels it
		return ctx.Err()
	}}
	h := hostWith(t, []host.Option{host.WithTimeout(time.Minute)}, o)
	h.Emit(plugin.Event{})
	<-entered

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := h.Stop(ctx)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Stop took %s", d)
	}
	if o.overlap.Load() {
		t.Error("Close ran while Handle was running")
	}
	if o.closed.Load() != 1 || err != nil {
		t.Errorf("closed %d times, Stop = %v; want one Close once Handle returned", o.closed.Load(), err)
	}
}

func TestHost_StopLeavesAStuckOutputOpen(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{})
	o := &fakeOutput{handle: func(context.Context, plugin.Event) error {
		close(entered)
		<-release // ignores ctx
		return nil
	}}
	h := hostWith(t, []host.Option{host.WithTimeout(100 * time.Millisecond)}, o)
	h.Emit(plugin.Event{})
	<-entered

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := h.Stop(ctx)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Stop took %s", d)
	}
	close(release)
	if o.closed.Load() != 0 || o.overlap.Load() {
		t.Errorf("closed %d times, overlap %v; a stuck output must not be closed", o.closed.Load(), o.overlap.Load())
	}
	if err == nil || !strings.Contains(err.Error(), "outputs[0]") || !strings.Contains(err.Error(), "not closed") {
		t.Errorf("Stop = %v, want the output named as not closed", err)
	}
}

// One action call at a time, a late Saved is kept, and the timeout is per action.

// lateAction is an action whose Apply waits for release and then changes the
// host, whatever its context says.
func lateAction(release <-chan struct{}) *fakeAction {
	a := &fakeAction{value: "original"}
	a.apply = func(context.Context, plugin.Request) (plugin.Result, error) {
		<-release
		prior := a.value
		a.value = "changed"
		return plugin.Result{Saved: plugin.State(prior)}, nil
	}
	return a
}

func TestAction_CallWhileBusyReturnsErrBusy(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	a := &fakeAction{apply: func(context.Context, plugin.Request) (plugin.Result, error) {
		calls.Add(1)
		<-release
		return plugin.Result{}, nil
	}}
	ah := actionHandle(t, a, host.WithTimeout(30*time.Millisecond))
	ctx := context.Background()
	if _, err := ah.Apply(ctx, plugin.Request{}); !errors.Is(err, host.ErrTimeout) {
		t.Fatalf("first Apply = %v, want ErrTimeout", err)
	}
	if !ah.Busy() {
		t.Error("Busy = false while the call runs")
	}
	if _, err := ah.Apply(ctx, plugin.Request{}); !errors.Is(err, host.ErrBusy) {
		t.Errorf("second Apply = %v, want ErrBusy", err)
	}
	if err := ah.Revert(ctx, nil); !errors.Is(err, host.ErrBusy) {
		t.Errorf("Revert = %v, want ErrBusy", err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("the action was called %d times, want 1", n)
	}
	close(release)
	waitFor(t, func() bool { return !ah.Busy() })
	if _, err := ah.Apply(ctx, plugin.Request{}); err != nil {
		t.Errorf("Apply after the call returned = %v", err)
	}
}

func TestAction_LateSavedIsKeptAndRevertRestores(t *testing.T) {
	release := make(chan struct{})
	a := lateAction(release)
	ah := actionHandle(t, a, host.WithTimeout(30*time.Millisecond))
	ctx := context.Background()

	if _, err := ah.Apply(ctx, plugin.Request{}); !errors.Is(err, host.ErrTimeout) {
		t.Fatalf("Apply = %v, want ErrTimeout", err)
	}
	if got := ah.LateSaved(); len(got) != 0 {
		t.Fatalf("LateSaved before the call returned = %q", got)
	}
	close(release)
	waitFor(t, func() bool { return !ah.Busy() })

	late := ah.LateSaved()
	if len(late) != 1 || string(late[0]) != "original" {
		t.Fatalf("LateSaved = %q, want the original value", late)
	}
	if again := ah.LateSaved(); len(again) != 0 {
		t.Errorf("LateSaved gave %q twice", again)
	}
	if err := ah.Revert(ctx, late[0]); err != nil || a.value != "original" {
		t.Errorf("Revert = %v, value = %q", err, a.value)
	}
}

func TestAction_LateSavedIsEmptyForADryRunAndFastCalls(t *testing.T) {
	a := &fakeAction{value: "original"}
	ah := actionHandle(t, a)
	if _, err := ah.Apply(context.Background(), plugin.Request{}); err != nil {
		t.Fatal(err)
	}
	if got := ah.LateSaved(); len(got) != 0 {
		t.Errorf("LateSaved = %q after an Apply that returned in time", got)
	}
}

func TestAction_TimeoutComesFromTheBlock(t *testing.T) {
	s := put(t, func() any { return &fakeSource{} })
	slow := put(t, func() any { return &fakeAction{value: "x"} })
	deflt := put(t, func() any { return &fakeAction{value: "y"} })
	h := newHost(t, cfg(t, "{type: tsource, id: "+s+"}", "",
		"{type: taction, id: "+slow+", timeout: 90ms}, "+block("taction", deflt)), host.WithTimeout(7*time.Second))
	got := h.Actions(config.LevelThrottle)
	if got[0].Timeout() != 90*time.Millisecond || got[1].Timeout() != 7*time.Second {
		t.Errorf("timeouts = %s and %s, want 90ms and the host's 7s", got[0].Timeout(), got[1].Timeout())
	}
}

func TestAction_BadTimeoutIsAConfigError(t *testing.T) {
	s := put(t, func() any { return &fakeSource{} })
	a := put(t, func() any { return &fakeAction{} })
	c := cfg(t, "{type: tsource, id: "+s+"}", "", block("taction", a))
	// Parse refuses a bad timeout, so break the block after it was parsed.
	c.Levels[0].Actions[0].Raw = []byte("{type: taction, id: " + a + ", timeout: soon}")
	_, err := host.New(c, env())
	es := asErrors(t, err)
	if len(es) != 1 || es[0].Path != "levels.throttle.actions[0].timeout" {
		t.Errorf("errors = %v, want one at the timeout", es)
	}
}

// Status asks Health of every plugin together, one at a time per plugin.

func TestHost_StatusRunsHealthChecksTogether(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var calls atomic.Int32
	hung := func() error { calls.Add(1); <-release; return nil }
	outs := []*starterOutput{{health: hung}, {health: hung}, {health: hung}}
	s := put(t, func() any { return &fakeSource{} })
	list := ""
	for i, o := range outs {
		id := put(t, func() any { return o })
		if i > 0 {
			list += ", "
		}
		list += block("toutput", id)
	}
	h := newHost(t, cfg(t, "{type: tsource, id: "+s+"}", list, ""), host.WithTimeout(150*time.Millisecond))
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	st := h.Status()
	if d := time.Since(start); d > 400*time.Millisecond {
		t.Errorf("Status took %s with three hung Health calls, want about one timeout", d)
	}
	for i := range outs {
		if st[i].State != host.StateUnhealthy || st[i].Timeouts != 1 {
			t.Errorf("status[%d] = %+v", i, st[i])
		}
	}
	h.Status() // the hung calls are not asked again
	if n := calls.Load(); n != 3 {
		t.Errorf("Health was called %d times, want 3", n)
	}
}
