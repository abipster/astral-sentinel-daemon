package loop_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/availability"
	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/loop"
	"github.com/abipster/astral-sentinel-daemon/internal/core/loop/looptest"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

func TestLoop_TicksAtTheConfiguredInterval(t *testing.T) {
	h := newHarness(t)
	src := looptest.NewSource("a", h.clock.Now, values("x.y", 1.0))
	h.srcs = append(h.srcs, src)
	h.start(1)
	for range 5 {
		h.tick()
	}
	steps := h.eng.Steps()
	if len(steps) != 5 {
		t.Fatalf("engine stepped %d times in 1s, want 5", len(steps))
	}
	for i, s := range steps {
		if want := t0.Add(time.Duration(i+1) * 200 * time.Millisecond); !s.now.Equal(want) {
			t.Errorf("step %d at %v, want %v", i, s.now, want)
		}
	}
}

func TestLoop_IntervalComesFromConfig(t *testing.T) {
	h := newHarness(t)
	h.opt.Interval = 500 * time.Millisecond
	h.start(1)
	h.clock.Advance(400 * time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	if n := len(h.eng.Steps()); n != 0 {
		t.Fatalf("stepped %d times after 400ms, want 0", n)
	}
	h.clock.Advance(100 * time.Millisecond)
	if !looptest.WaitFor(wait, func() bool { return len(h.eng.Steps()) == 1 }) {
		t.Fatal("no tick at 500ms")
	}
}

func TestLoop_HangingSourceNeverBlocksTheTick(t *testing.T) {
	h := newHarness(t)
	h.opt.ReadDeadline = 30 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	hung := &looptest.Source{SourceName: "hung", ReadFunc: func(context.Context) (plugin.Sample, error) {
		<-release // ignores ctx on purpose
		return plugin.Sample{}, nil
	}}
	ok := looptest.NewSource("ok", h.clock.Now, values("ok.v", 2.0))
	h.srcs = []plugin.Source{hung, ok}
	h.start(1)

	for i := range 3 {
		began := time.Now()
		h.tick()
		if took := time.Since(began); took > 30*time.Millisecond+400*time.Millisecond {
			t.Errorf("tick %d took %v, want about the 30ms read deadline", i, took)
		}
	}
	if n := hung.Reads(); n != 1 {
		t.Errorf("the hung source was read %d times, want 1", n)
	}
	for i, s := range h.eng.Steps() {
		if s.r["ok.v"].Value != 2 {
			t.Errorf("step %d: the healthy source's metric is missing: %v", i, s.r)
		}
	}
	if st := h.l.Stats().Sources[0]; st.Name != "hung" || st.Timeouts != 3 || st.Errors != 0 {
		t.Errorf("hung source stats = %+v, want 3 timeouts", st)
	}
}

func TestLoop_ReadsAreConcurrent(t *testing.T) {
	h := newHarness(t)
	h.opt.ReadDeadline = time.Second
	for i := range 3 {
		h.srcs = append(h.srcs, &looptest.Source{SourceName: fmt.Sprint("s", i), ReadFunc: func(context.Context) (plugin.Sample, error) {
			time.Sleep(60 * time.Millisecond)
			return plugin.Sample{At: h.clock.Now(), Values: values(fmt.Sprint("m", i), 1.0)}, nil
		}})
	}
	h.start(1)
	began := time.Now()
	h.tick()
	if took := time.Since(began); took >= 170*time.Millisecond {
		t.Errorf("a tick over three 60ms sources took %v, want about 60ms", took)
	}
	if r := h.eng.Steps()[0].r; len(r) != 3 {
		t.Errorf("readings = %v, want all three metrics", r)
	}
}

func TestLoop_FailedReadIsNeverAZero(t *testing.T) {
	h := newHarness(t)
	failing := &looptest.Source{SourceName: "failing", ReadFunc: func(context.Context) (plugin.Sample, error) {
		return plugin.Sample{Values: values("f.v", 0.0)}, fmt.Errorf("source failing: %w", plugin.ErrReadFailed)
	}}
	panicking := &looptest.Source{SourceName: "panicking", ReadFunc: func(context.Context) (plugin.Sample, error) {
		panic("boom")
	}}
	good := looptest.NewSource("good", h.clock.Now, values("g.v", 3.0))
	h.srcs = []plugin.Source{failing, panicking, good}
	tr, err := availability.New([]string{"failing", "panicking", "good"}, availability.Options{})
	if err != nil {
		t.Fatal(err)
	}
	h.av = tr
	h.start(1)
	h.tick()
	h.tick()
	for i, s := range h.eng.Steps() {
		if _, ok := s.r["f.v"]; ok {
			t.Errorf("step %d: a failed read reached the engine: %v", i, s.r)
		}
		if s.r["g.v"].Value != 3 || len(s.r) != 1 {
			t.Errorf("step %d: readings = %v, want only g.v", i, s.r)
		}
	}
	st := h.l.Stats().Sources
	if st[0].Errors != 2 || st[1].Errors != 2 {
		t.Errorf("source stats = %+v, want 2 errors each for the failing and panicking sources", st)
	}
}

func TestLoop_PanickingSourceIsReadFailed(t *testing.T) {
	h := newHarness(t)
	var got atomic.Value
	h.av = availabilityFunc(func(rs []availability.Result) { got.Store(rs[0].Err) })
	h.srcs = []plugin.Source{&looptest.Source{SourceName: "p", ReadFunc: func(context.Context) (plugin.Sample, error) {
		panic("boom")
	}}}
	h.start(1)
	h.tick()
	if err, _ := got.Load().(error); !errors.Is(err, plugin.ErrReadFailed) {
		t.Fatalf("result error = %v, want ErrReadFailed", err)
	}
	h.tick() // the loop keeps running
}

// availabilityFunc is an Availability that only looks at the results.
type availabilityFunc func([]availability.Result)

func (f availabilityFunc) Step(_ time.Time, rs []availability.Result) availability.Output {
	f(rs)
	return availability.Output{}
}

func TestLoop_LateResultIsDropped(t *testing.T) {
	h := newHarness(t)
	h.opt.ReadDeadline = 20 * time.Millisecond
	var calls atomic.Int32
	lateDone := make(chan struct{})
	h.srcs = []plugin.Source{&looptest.Source{SourceName: "slow", ReadFunc: func(context.Context) (plugin.Sample, error) {
		if calls.Add(1) == 1 {
			defer close(lateDone)
			time.Sleep(60 * time.Millisecond)
			return plugin.Sample{At: h.clock.Now(), Values: values("v", 99.0)}, nil
		}
		return plugin.Sample{At: h.clock.Now(), Values: values("v", 1.0)}, nil
	}}}
	h.start(1)
	h.tick()
	<-lateDone
	time.Sleep(10 * time.Millisecond)
	h.tick()
	h.tick()
	steps := h.eng.Steps()
	if _, ok := steps[0].r["v"]; ok {
		t.Errorf("tick 1 has a value: %v", steps[0].r)
	}
	for i, s := range steps[1:] {
		if s.r["v"].Value != 1 {
			t.Errorf("tick %d readings = %v, want the fresh value 1, never the late 99", i+2, s.r)
		}
	}
}

func TestLoop_SamplesMergeThroughAvailability(t *testing.T) {
	h := newHarness(t)
	h.srcs = []plugin.Source{
		looptest.NewSource("seen", h.clock.Now, values("seen.v", 1.0)),
		looptest.NewSource("hidden", h.clock.Now, values("hidden.v", 2.0)),
	}
	h.av = passAvailability{hide: map[string]bool{"hidden": true}}
	h.start(1)
	h.tick()
	r := h.eng.Steps()[0].r
	if _, ok := r["hidden.v"]; ok || r["seen.v"].Value != 1 || len(r) != 1 {
		t.Fatalf("readings = %v, want only seen.v", r)
	}
}

func levelChanged(now time.Time) policy.Event {
	return policy.LevelChanged{At: now, From: policy.LevelOK, To: config.LevelWarn, Direction: policy.Escalate}
}

func TestLoop_EventsReachExecutorWhenDispatcherBlocks(t *testing.T) {
	h := newHarness(t)
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	h.dsp.dispatchFunc = func() { <-block }
	h.eng.stepFunc = func(now time.Time, _ policy.Readings) []policy.Event { return []policy.Event{levelChanged(now)} }
	h.opt.QueueSize = 1
	h.start(1)

	for range 5 {
		h.tick() // each tick still completes: cadence kept
	}
	if !looptest.WaitFor(wait, func() bool { return len(h.exe.Events()) >= 1 }) {
		t.Fatal("the executor never received the event")
	}
	if d := h.l.Stats().DroppedEvents; d == 0 {
		t.Error("DroppedEvents = 0, want the full dispatcher queue to drop")
	}
}

func TestLoop_DispatchesBeforeExecuting(t *testing.T) {
	h := newHarness(t)
	ord := &order{}
	h.dsp.order, h.exe.order = ord, ord
	h.opt.NotifyWait = time.Second
	h.dsp.dispatchFunc = func() { time.Sleep(20 * time.Millisecond) }
	var once atomic.Bool
	h.eng.stepFunc = func(now time.Time, _ policy.Readings) []policy.Event {
		if once.CompareAndSwap(false, true) {
			return []policy.Event{levelChanged(now)}
		}
		return nil
	}
	h.start(1)
	h.tick()
	if !looptest.WaitFor(wait, func() bool { return len(ord.list()) == 2 }) {
		t.Fatalf("ops = %v", ord.list())
	}
	if got := ord.list(); got[0] != "dispatch" || got[1] != "submit" {
		t.Fatalf("ops = %v, want dispatch before submit (Rule 3)", got)
	}
}

func TestLoop_PanickingConsumerDoesNotStopTheLoop(t *testing.T) {
	h := newHarness(t)
	h.dsp.dispatchFunc = func() { panic("dispatcher") }
	var obs atomic.Int32
	h.opt.Observer = loop.ObserverFunc(func(loop.Observation) { obs.Add(1); panic("observer") })
	h.opt.Journal = journalFunc(func(policy.Event) { panic("journal") })
	h.eng.stepFunc = func(now time.Time, _ policy.Readings) []policy.Event { return []policy.Event{levelChanged(now)} }
	h.start(1)
	h.tick()
	h.tick()
	if !looptest.WaitFor(wait, func() bool { return len(h.exe.Events()) == 2 }) {
		t.Fatalf("executor got %d events, want 2", len(h.exe.Events()))
	}

	h2 := newHarness(t)
	h2.exe.submitFunc = func() { panic("executor") }
	h2.eng.stepFunc = h.eng.stepFunc
	h2.start(1)
	h2.tick()
	h2.tick()
	if !looptest.WaitFor(wait, func() bool { return len(h2.dsp.Events()) == 2 }) {
		t.Fatalf("dispatcher got %d events, want 2", len(h2.dsp.Events()))
	}
}

type journalFunc func(policy.Event)

func (f journalFunc) Record(ev policy.Event) { f(ev) }

func TestLoop_JournalRecordsEngineEvents(t *testing.T) {
	h := newHarness(t)
	var n atomic.Int32
	h.opt.Journal = journalFunc(func(policy.Event) { n.Add(1) })
	h.eng.stepFunc = func(now time.Time, _ policy.Readings) []policy.Event { return []policy.Event{levelChanged(now)} }
	h.start(1)
	h.tick()
	if n.Load() != 1 {
		t.Fatalf("journal got %d events, want 1", n.Load())
	}
}

func TestLoop_SlowTickIsAnOverrun(t *testing.T) {
	h := newHarness(t)
	var first atomic.Bool
	h.eng.stepFunc = func(time.Time, policy.Readings) []policy.Event {
		if first.CompareAndSwap(false, true) {
			h.clock.Advance(500 * time.Millisecond) // two ticks pass during the step
		}
		return nil
	}
	h.start(1)
	h.clock.Advance(200 * time.Millisecond)
	if !looptest.WaitFor(wait, func() bool { return h.l.Stats().Ticks == 2 }) {
		t.Fatalf("ticks = %d, want 2", h.l.Stats().Ticks)
	}
	time.Sleep(30 * time.Millisecond)
	st := h.l.Stats()
	if st.Ticks != 2 {
		t.Errorf("ticks = %d, want 2: missed ticks are skipped, not replayed", st.Ticks)
	}
	if st.Overruns != 1 || st.Max != 500*time.Millisecond {
		t.Errorf("stats = %+v, want 1 overrun and Max 500ms", st)
	}
}

func TestLoop_LatencyIsMeasured(t *testing.T) {
	h := newHarness(t)
	h.eng.stepFunc = func(time.Time, policy.Readings) []policy.Event {
		h.clock.Advance(3 * time.Millisecond)
		return nil
	}
	h.start(1)
	h.tick()
	h.tick()
	st := h.l.Stats()
	if st.Last != 3*time.Millisecond || st.Max != 3*time.Millisecond || st.Sum != 6*time.Millisecond || st.Overruns != 0 {
		t.Fatalf("stats = %+v, want Last = Max = 3ms, Sum = 6ms", st)
	}
}

func TestLoop_ReadyAfterTheFirstTick(t *testing.T) {
	h := newHarness(t)
	h.srcs = []plugin.Source{&looptest.Source{SourceName: "dead", ReadFunc: func(context.Context) (plugin.Sample, error) {
		return plugin.Sample{}, plugin.ErrDeviceGone
	}}}
	h.start(1)
	if n := h.note.Count("READY=1"); n != 0 {
		t.Fatalf("READY sent %d times before the first tick", n)
	}
	h.tick()
	h.tick()
	h.tick()
	if n := h.note.Count("READY=1"); n != 1 {
		t.Fatalf("READY sent %d times, want once even though every source failed", n)
	}
}

func TestLoop_NotifyErrorIsNotFatal(t *testing.T) {
	h := newHarness(t)
	h.note.Err = errors.New("no socket")
	h.start(1)
	h.tick()
	h.tick()
	if err := h.stop(); err != nil {
		t.Fatalf("Run = %v", err)
	}
}

func TestLoop_WatchdogOnlyWhileHealthy(t *testing.T) {
	h := newHarness(t)
	h.opt.WatchdogInterval = 15 * time.Second
	h.opt.Interval, h.opt.HealthWindow = time.Second, 2*time.Second
	h.srcs = []plugin.Source{&looptest.Source{SourceName: "lost", ReadFunc: func(context.Context) (plugin.Sample, error) {
		return plugin.Sample{}, plugin.ErrDeviceGone // sensor loss alone is healthy
	}}}
	hang := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unhang := func() { releaseOnce.Do(func() { close(release) }) }
	h.eng.stepFunc = func(time.Time, policy.Readings) []policy.Event {
		select {
		case <-hang:
			<-release
		default:
		}
		return nil
	}
	h.start(2)
	t.Cleanup(unhang) // runs before the harness stops the loop

	for want := 1; want <= 2; want++ {
		for range 15 {
			h.tick()
		}
		if !looptest.WaitFor(wait, func() bool { return h.note.Count("WATCHDOG=1") == want }) {
			t.Fatalf("WATCHDOG sent %d times after %ds, want %d", h.note.Count("WATCHDOG=1"), 15*want, want)
		}
	}

	close(hang)
	h.clock.Advance(time.Second) // this tick hangs in the engine
	for range 3 {
		h.clock.Advance(15 * time.Second)
	}
	time.Sleep(30 * time.Millisecond)
	if n := h.note.Count("WATCHDOG=1"); n != 2 {
		t.Fatalf("WATCHDOG sent %d times, want no more after the engine hung", n)
	}
	unhang() // let the hung tick end so the loop can stop
}

// orderNotifier records the states into an order.
type orderNotifier struct{ o *order }

func (n orderNotifier) Notify(state string) (bool, error) { n.o.add(state); return true, nil }

func TestLoop_CleanStopOnASignal(t *testing.T) {
	h := newHarness(t)
	ord := &order{}
	h.exe.order = ord
	h.opt.StopTimeout = time.Second
	h.opt.Teardown = []loop.Teardown{func(context.Context) error { ord.add("host stop"); return nil }}
	h.opt.Clock = h.clock
	l, err := loop.New(nil, h.av, h.eng, h.dsp, h.exe, withNotifier(h.opt, orderNotifier{ord}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	h.clock.WaitTickers(1, wait)
	h.clock.Advance(200 * time.Millisecond)
	looptest.WaitFor(wait, func() bool { return l.Stats().Ticks == 1 })

	began := time.Now()
	cancel() // what SIGTERM does through signal.NotifyContext
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
	case <-time.After(wait):
		t.Fatal("Run did not return")
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("shutdown took %v, more than StopTimeout", took)
	}
	want := []string{"READY=1", "STOPPING=1", "executor shutdown", "host stop"}
	if got := ord.list(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if err := l.Run(context.Background()); !errors.Is(err, loop.ErrStopped) {
		t.Errorf("second Run = %v, want ErrStopped", err)
	}
}

func withNotifier(o loop.Options, n interface {
	Notify(string) (bool, error)
}) loop.Options {
	o.Notifier = n
	return o
}

func TestLoop_StuckConsumerCannotHoldShutdown(t *testing.T) {
	h := newHarness(t)
	h.opt.StopTimeout = 200 * time.Millisecond
	forever := make(chan struct{})
	t.Cleanup(func() { close(forever) })
	h.dsp.dispatchFunc = func() { <-forever }
	h.exe.shutdownFunc = func(context.Context) error { <-forever; return nil }
	var tornDown atomic.Bool
	h.opt.Teardown = []loop.Teardown{
		func(context.Context) error { <-forever; return nil },
		func(context.Context) error { tornDown.Store(true); return nil },
	}
	h.eng.stepFunc = func(now time.Time, _ policy.Readings) []policy.Event { return []policy.Event{levelChanged(now)} }
	h.start(1)
	h.tick()
	began := time.Now()
	err := h.stop()
	if took := time.Since(began); took > 200*time.Millisecond+300*time.Millisecond {
		t.Errorf("shutdown took %v with stuck consumers, want about StopTimeout", took)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Run = %v, want a deadline error", err)
	}
	// Past the deadline a later step is still started, not waited for.
	if !looptest.WaitFor(wait, tornDown.Load) {
		t.Error("a later teardown step was skipped")
	}
}

func TestLoop_TeardownErrorsAreReturned(t *testing.T) {
	h := newHarness(t)
	boom := errors.New("boom")
	h.exe.shutdownFunc = func(context.Context) error { return boom }
	h.opt.Teardown = []loop.Teardown{func(context.Context) error { panic("teardown") }}
	h.start(1)
	err := h.stop()
	if !errors.Is(err, boom) || err == nil {
		t.Fatalf("Run = %v, want the executor error", err)
	}
}

func TestLoop_ObserverGetsEveryTickWithoutBlocking(t *testing.T) {
	h := newHarness(t)
	h.srcs = []plugin.Source{looptest.NewSource("pins", h.clock.Now, pinValues(5))}
	got := make(chan loop.Observation, 10)
	block := make(chan struct{})
	var calls atomic.Int32
	h.opt.Observer = loop.ObserverFunc(func(o loop.Observation) {
		got <- o
		if calls.Add(1) == 1 {
			<-block // a slow observer
		}
	})
	h.start(1)
	h.tick()
	o := <-got
	if o.At != t0.Add(200*time.Millisecond) || o.Readings[policy.MetricPinCurrentMax].Value != 5 || o.Stats.Ticks != 1 {
		t.Fatalf("observation = %+v, want the readings with the derived pin max", o)
	}
	for range 5 {
		h.tick() // the observer is stuck: ticks go on
	}
	close(block)
	if !looptest.WaitFor(wait, func() bool { return h.l.Stats().DroppedObservations > 0 }) {
		t.Fatal("DroppedObservations = 0 with a busy observer")
	}
	last := <-got
	if last.Stats.Ticks < 2 {
		t.Errorf("the observer got tick %d next, want a later one", last.Stats.Ticks)
	}
}

func pinValues(a float64) map[string]float64 {
	m := map[string]float64{}
	for n := 1; n <= 6; n++ {
		m[plugin.PinCurrent(n)] = a
		m[plugin.PinVoltage(n)] = 12
	}
	return m
}

func TestLoop_CancelReachesTheEngine(t *testing.T) {
	h := newHarness(t)
	h.start(1)
	at := t0.Add(time.Second)
	if err := h.l.CancelEngine(at); err != nil {
		t.Fatal(err)
	}
	if len(h.eng.cancels) != 1 || !h.eng.cancels[0].Equal(at) {
		t.Fatalf("engine cancels = %v", h.eng.cancels)
	}
	if !looptest.WaitFor(wait, func() bool { return len(h.exe.Events()) == 1 && len(h.dsp.Events()) == 1 }) {
		t.Fatal("the cancel's events did not reach the dispatcher and the executor")
	}
	if err := h.l.EndCountdown(at, policy.ReasonSignalLost); err != nil || h.eng.ended[0] != policy.ReasonSignalLost {
		t.Fatalf("EndCountdown = %v, ended = %v", err, h.eng.ended)
	}
	if s := h.l.EngineState(); s.Level != policy.LevelOK {
		t.Errorf("EngineState = %+v", s)
	}
	_ = h.stop()
	if err := h.l.CancelEngine(at); !errors.Is(err, loop.ErrStopped) {
		t.Errorf("CancelEngine after stop = %v, want ErrStopped", err)
	}
}

// TestLoop_CountdownEndedReturnsTheEngineToPause uses the real engine: the
// executor ending a countdown aborts it and the level is back at pause.
func TestLoop_CountdownEndedReturnsTheEngineToPause(t *testing.T) {
	cfg := &config.Config{
		Version: 1, Sources: []config.RawBlock{{Type: "pins"}},
		Rules:    []config.Rule{{Metric: policy.MetricPinCurrentMax, Above: 9, For: 200 * time.Millisecond, Level: config.LevelPoweroff}},
		Settings: config.DefaultSettings(),
	}
	eng, err := policy.New(cfg, policy.DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	src := looptest.NewSource("pins", h.clock.Now, pinValues(10))
	h.srcs = []plugin.Source{src}
	l, err := loop.New(h.srcs, h.av, eng, h.dsp, h.exe, withNotifier(withClock(h.opt, h.clock), h.note))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v", err)
		}
	}()
	h.clock.WaitTickers(1, wait)
	for i := range 3 {
		h.clock.Advance(200 * time.Millisecond)
		looptest.WaitFor(wait, func() bool { return l.Stats().Ticks == uint64(i+1) })
	}
	if s := l.EngineState(); s.Level != config.LevelPoweroff || s.Countdown == nil {
		t.Fatalf("engine state = %+v, want a running countdown", s)
	}
	if err := l.EndCountdown(h.clock.Now(), policy.ReasonRecovered); err != nil {
		t.Fatal(err)
	}
	if s := l.EngineState(); s.Level != config.LevelPause || s.Countdown != nil {
		t.Fatalf("engine state = %+v, want pause with no countdown", s)
	}
}

func withClock(o loop.Options, c loop.Clock) loop.Options {
	o.Clock = c
	return o
}

func TestLoop_ReadLive(t *testing.T) {
	h := newHarness(t)
	good := looptest.NewSource("good", h.clock.Now, values("g.v", 4.0))
	bad := &looptest.Source{SourceName: "bad", ReadFunc: func(context.Context) (plugin.Sample, error) {
		return plugin.Sample{}, plugin.ErrReadFailed
	}}
	h.srcs = []plugin.Source{good, bad}
	h.start(1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r, err := h.l.ReadLive(ctx)
	if err != nil || len(r) != 1 || r["g.v"].Value != 4 {
		t.Fatalf("ReadLive = %v, %v; want only g.v", r, err)
	}
	if good.Reads() != 1 {
		t.Errorf("good read %d times, want 1 fresh read", good.Reads())
	}

	done, cancelDone := context.WithCancel(context.Background())
	cancelDone()
	if _, err := h.l.ReadLive(done); err == nil {
		t.Error("ReadLive with a done ctx = nil error")
	}
	_ = h.stop()
	if _, err := h.l.ReadLive(context.Background()); !errors.Is(err, loop.ErrStopped) {
		t.Errorf("ReadLive after stop = %v, want ErrStopped", err)
	}
}

func TestNew_BadOptions(t *testing.T) {
	av, eng, dsp, exe := passAvailability{}, &fakeEngine{}, &fakeDispatcher{}, &fakeExecutor{}
	ok := loop.Options{Interval: time.Second}
	tests := []struct {
		name string
		call func() error
	}{
		{"nil engine", func() error { _, err := loop.New(nil, av, nil, dsp, exe, ok); return err }},
		{"nil source", func() error { _, err := loop.New([]plugin.Source{nil}, av, eng, dsp, exe, ok); return err }},
		{"no interval", func() error { _, err := loop.New(nil, av, eng, dsp, exe, loop.Options{}); return err }},
		{"negative", func() error {
			_, err := loop.New(nil, av, eng, dsp, exe, loop.Options{Interval: time.Second, StopTimeout: -1})
			return err
		}},
	}
	for _, tt := range tests {
		if err := tt.call(); !errors.Is(err, loop.ErrBadOptions) {
			t.Errorf("%s: err = %v, want ErrBadOptions", tt.name, err)
		}
	}
	if _, err := loop.New(nil, av, eng, dsp, exe, ok); err != nil {
		t.Errorf("defaults: %v", err)
	}
}

// TestLoop_SamplesStampedDuringTheReadEscalate covers real sources, which
// stamp Sample.At with the clock inside Read: time passes during the read.
// The engine must still know those readings, so a breach escalates.
func TestLoop_SamplesStampedDuringTheReadEscalate(t *testing.T) {
	cfg := &config.Config{
		Version: 1, Sources: []config.RawBlock{{Type: "pins"}},
		Rules:    []config.Rule{{Metric: policy.MetricPinCurrentMax, Above: 9, For: 200 * time.Millisecond, Level: config.LevelPoweroff}},
		Settings: config.DefaultSettings(),
	}
	eng, err := policy.New(cfg, policy.DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	src := &looptest.Source{SourceName: "pins", ReadFunc: func(context.Context) (plugin.Sample, error) {
		h.clock.Advance(time.Millisecond) // the read takes time
		return plugin.Sample{At: h.clock.Now(), Values: pinValues(10)}, nil
	}}
	h.srcs = []plugin.Source{src}
	l, err := loop.New(h.srcs, h.av, eng, h.dsp, h.exe, withNotifier(withClock(h.opt, h.clock), h.note))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v", err)
		}
	}()
	h.clock.WaitTickers(1, wait)
	for i := range 3 {
		h.clock.Advance(200 * time.Millisecond)
		looptest.WaitFor(wait, func() bool { return l.Stats().Ticks == uint64(i+1) })
	}
	if s := l.EngineState(); s.Level != config.LevelPoweroff {
		t.Fatalf("engine state = %+v, want poweroff: readings stamped during the read were dropped", s)
	}
}

// TestLoop_ReadLiveAppliesAvailability: the final check sees what a tick
// would. While the GPU driver is switching, the GPU source's values are
// left out, and the mode change the live read found is dispatched. The first
// mode reading only sets the baseline: it emits no ModeChanged.
func TestLoop_ReadLiveAppliesAvailability(t *testing.T) {
	h := newHarness(t)
	mode := looptest.NewSource(availability.DefaultModeSource, h.clock.Now,
		values(plugin.MetricGPUDriverNVIDIA, 1.0, plugin.MetricGPUDriverVFIOPCI, 0.0))
	gpu := looptest.NewSource("nvml", h.clock.Now, values("gpu.v", 5.0))
	host := looptest.NewSource("host", h.clock.Now, values("host.v", 3.0))
	tr, err := availability.New([]string{mode.Name(), gpu.Name(), host.Name()}, availability.Options{})
	if err != nil {
		t.Fatal(err)
	}
	h.av = tr
	h.srcs = []plugin.Source{mode, gpu, host}
	h.start(1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if r, err := h.l.ReadLive(ctx); err != nil || r["gpu.v"].Value != 5 {
		t.Fatalf("baseline ReadLive = %v, %v; want gpu.v while on nvidia", r, err)
	}
	mode.Set(values(plugin.MetricGPUDriverNVIDIA, 1.0, plugin.MetricGPUDriverVFIOPCI, 1.0))
	r, err := h.l.ReadLive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r["gpu.v"]; ok || r["host.v"].Value != 3 {
		t.Fatalf("ReadLive = %v, want host.v and no gpu.v while switching", r)
	}
	if !looptest.WaitFor(wait, func() bool {
		for _, ev := range h.dsp.Events() {
			if mc, ok := ev.(availability.ModeChanged); ok && mc.To == availability.ModeSwitching {
				return true
			}
		}
		return false
	}) {
		t.Errorf("dispatched %v, want the ModeChanged to switching", h.dsp.Events())
	}
}

// TestLoop_ReadLiveWithNothingUsableIsEmpty: when availability lets no
// sample through, the final check gets no reading, so it cannot pass.
func TestLoop_ReadLiveWithNothingUsableIsEmpty(t *testing.T) {
	h := newHarness(t)
	h.srcs = []plugin.Source{looptest.NewSource("gone", h.clock.Now, values("g.v", 4.0))}
	h.av = passAvailability{hide: map[string]bool{"gone": true}}
	h.start(1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if r, err := h.l.ReadLive(ctx); err != nil || len(r) != 0 {
		t.Fatalf("ReadLive = %v, %v; want no readings", r, err)
	}
}
