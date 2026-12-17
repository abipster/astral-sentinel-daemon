package dispatch_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/availability"
	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/dispatch"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

var t0 = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

type call struct {
	out int
	ev  plugin.Event
}

// fakeSink records every EmitTo call. full lists outputs that refuse events.
type fakeSink struct {
	mu    sync.Mutex
	refs  []dispatch.OutputRef
	calls []call
	full  map[int]bool
	order *[]string
}

func newSink(blocks ...string) *fakeSink {
	s := &fakeSink{full: map[int]bool{}}
	for i, b := range blocks {
		s.refs = append(s.refs, dispatch.OutputRef{Index: i, Type: "fake", Raw: []byte(b)})
	}
	return s
}

func (s *fakeSink) Outputs() []dispatch.OutputRef { return s.refs }

func (s *fakeSink) EmitTo(i int, ev plugin.Event) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.order != nil {
		*s.order = append(*s.order, fmt.Sprintf("emit %d", i))
	}
	if s.full[i] {
		return false
	}
	s.calls = append(s.calls, call{i, ev})
	return true
}

func (s *fakeSink) to(i int) []plugin.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	var evs []plugin.Event
	for _, c := range s.calls {
		if c.out == i {
			evs = append(evs, c.ev)
		}
	}
	return evs
}

func plain(n int) []string {
	b := make([]string, n)
	for i := range b {
		b[i] = "{type: fake}"
	}
	return b
}

func newDisp(t *testing.T, s dispatch.Sink, cooldown time.Duration) *dispatch.Dispatcher {
	t.Helper()
	d, err := dispatch.New(s, dispatch.Options{Cooldown: cooldown})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func escalate(at time.Time, to config.LevelName) policy.LevelChanged {
	return policy.LevelChanged{At: at, From: config.LevelWarn, To: to, Direction: policy.Escalate,
		Rule: &policy.RuleRef{Index: 2, Metric: "m"}, Metric: "m", Value: 91}
}

func TestDispatch_FanOutToEveryOutput(t *testing.T) {
	s := newSink(plain(3)...)
	var order []string
	s.order = &order
	d := newDisp(t, s, 0)
	r := d.Dispatch(t0, escalate(t0, config.LevelThrottle))
	if r.Queued != 3 {
		t.Errorf("Queued = %d, want 3", r.Queued)
	}
	for i := range 3 {
		evs := s.to(i)
		if len(evs) != 1 {
			t.Fatalf("output %d got %d events", i, len(evs))
		}
		ev := evs[0]
		if ev.Kind != plugin.EventLevelChange || ev.Level != 2 || ev.LevelName != "throttle" {
			t.Errorf("output %d: %+v", i, ev)
		}
	}
	if fmt.Sprint(order) != "[emit 0 emit 1 emit 2]" {
		t.Errorf("order = %v", order)
	}
	ev := s.to(0)[0]
	if ev.Values["m"] != 91 || ev.Fields["from"] != "warn" || ev.Fields["to"] != "throttle" ||
		ev.Fields["direction"] != "escalate" || ev.Fields["rule"] != "2" || ev.Fields["metric"] != "m" || !ev.At.Equal(t0) {
		t.Errorf("fields = %+v", ev)
	}
}

func TestMapping_EventsMapOntoPluginEvent(t *testing.T) {
	recoverStep := policy.LevelChanged{At: t0, From: config.LevelThrottle, To: config.LevelWarn, Direction: policy.Recover, Metric: "m", Value: 1}
	tests := []struct {
		name string
		in   any
		kind plugin.EventKind
		want string
	}{
		{"LevelChanged escalate", escalate(t0, config.LevelWarn), plugin.EventLevelChange, "level_changed"},
		{"LevelChanged recover", recoverStep, plugin.EventRecovery, "level_changed"},
		{"Recovered", policy.Recovered{At: t0}, plugin.EventRecovery, "recovered"},
		{"Latched", policy.Latched{At: t0}, plugin.EventAlert, "latched"},
		{"LatchCleared", policy.LatchCleared{At: t0}, plugin.EventRecovery, "latch_cleared"},
		{"PoweroffStart", policy.PoweroffStart{At: t0, Countdown: time.Minute, Armed: true}, plugin.EventAlert, "poweroff_start"},
		{"PoweroffAbort", policy.PoweroffAbort{At: t0, Reason: policy.ReasonCancelled}, plugin.EventAlert, "poweroff_abort"},
		{"SignalLost", policy.SignalLost{At: t0, Metrics: []string{"a", "b"}}, plugin.EventAlert, "signal_lost"},
		{"SignalRestored", policy.SignalRestored{At: t0, Metrics: []string{"a"}}, plugin.EventRecovery, "signal_restored"},
		{"SourceDegraded", availability.SourceDegraded{At: t0, Source: "s1", Mode: availability.ModeHost}, plugin.EventAlert, "source_degraded"},
		{"SourceRestored", availability.SourceRestored{At: t0, Source: "s1"}, plugin.EventRecovery, "source_restored"},
		{"ModeStuck", availability.ModeStuck{At: t0}, plugin.EventAlert, "mode_stuck"},
		{"ModeChanged", availability.ModeChanged{At: t0, To: availability.ModeVM}, plugin.EventSourceState, "mode_changed"},
		{"SourceStateChanged", availability.SourceStateChanged{At: t0, Source: "s1", To: availability.StateUnavailable}, plugin.EventSourceState, "source_state_changed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newSink(plain(1)...)
			r := newDisp(t, s, 0).Dispatch(t0, tt.in)
			evs := s.to(0)
			if len(evs) != 1 || len(r.Events) != 1 {
				t.Fatalf("got %d events", len(evs))
			}
			if evs[0].Kind != tt.kind || evs[0].Fields["name"] != tt.want {
				t.Errorf("kind %q name %q, want %q %q", evs[0].Kind, evs[0].Fields["name"], tt.kind, tt.want)
			}
			if evs[0].Message == "" || evs[0].LevelName == "" {
				t.Errorf("empty message or level name: %+v", evs[0])
			}
		})
	}
}

func TestMapping_DetailFields(t *testing.T) {
	s := newSink(plain(1)...)
	d := newDisp(t, s, 0)
	d.Dispatch(t0,
		policy.PoweroffStart{At: t0, Countdown: 30 * time.Second, HardTrip: true, Armed: false, Rule: policy.RuleRef{Index: 4, Metric: "m"}},
		availability.SourceDegraded{At: t0, Source: "s1", Mode: availability.ModeVM, Reason: availability.ReasonDeviceGone},
		policy.SignalLost{At: t0, Metrics: []string{"a", "b"}},
	)
	evs := s.to(0)
	want := []map[string]string{
		{"countdown": "30s", "hard_trip": "true", "armed": "false", "rule": "4"},
		{"source": "s1", "mode": "vm", "reason": "device_gone"},
		{"metrics": "a,b"},
	}
	for i, w := range want {
		for k, v := range w {
			if evs[i].Fields[k] != v {
				t.Errorf("event %d field %s = %q, want %q", i, k, evs[i].Fields[k], v)
			}
		}
	}
}

func TestDispatch_UnknownInputIsIgnored(t *testing.T) {
	s := newSink(plain(2)...)
	d := newDisp(t, s, 0)
	r := d.Dispatch(t0, "text", 42, nil, &policy.Recovered{})
	if r.Queued != 0 || len(s.calls) != 0 {
		t.Errorf("sent something: %+v", r)
	}
	if got := d.Stats().Unknown; got != 4 {
		t.Errorf("Unknown = %d, want 4", got)
	}
}

func TestDispatch_LevelFollowsLevelChanged(t *testing.T) {
	s := newSink(plain(1)...)
	d := newDisp(t, s, 0)
	probe := func(src string) availability.SourceStateChanged {
		return availability.SourceStateChanged{At: t0, Source: src}
	}
	d.Dispatch(t0,
		probe("a"),
		escalate(t0, config.LevelLockClocks),
		probe("b"),
		policy.Recovered{At: t0},
		probe("c"),
	)
	var got []string
	for _, ev := range s.to(0) {
		got = append(got, ev.LevelName)
	}
	if fmt.Sprint(got) != "[ok lock_clocks lock_clocks ok ok]" {
		t.Errorf("levels = %v", got)
	}
}

func degraded(at time.Time, src string) availability.SourceDegraded {
	return availability.SourceDegraded{At: at, Source: src, Mode: availability.ModeHost}
}

func TestDedup_IdenticalEventsInCooldownAreSentOnce(t *testing.T) {
	s := newSink(plain(2)...)
	d := newDisp(t, s, 5*time.Minute)
	d.Dispatch(t0, degraded(t0, "hwmon"))
	d.Dispatch(t0.Add(time.Minute), degraded(t0, "hwmon"))
	d.Dispatch(t0.Add(4*time.Minute+59*time.Second), degraded(t0, "hwmon"))
	for i := range 2 {
		if n := len(s.to(i)); n != 1 {
			t.Errorf("output %d got %d, want 1", i, n)
		}
	}
	if got := d.Stats().Suppressed; got != 2 {
		t.Errorf("Suppressed = %d, want 2", got)
	}
	r := d.Dispatch(t0.Add(5*time.Minute), degraded(t0, "hwmon"))
	if r.Queued != 2 {
		t.Errorf("at 5m Queued = %d, want 2", r.Queued)
	}
}

func TestDedup_DifferentLevelOrSourceIsNotADuplicate(t *testing.T) {
	s := newSink(plain(1)...)
	d := newDisp(t, s, 5*time.Minute)
	d.Dispatch(t0, escalate(t0, config.LevelThrottle))
	d.Dispatch(t0.Add(time.Second), escalate(t0, config.LevelLockClocks), degraded(t0, "a"), degraded(t0, "b"))
	if n := len(s.to(0)); n != 4 {
		t.Errorf("sent %d, want 4", n)
	}
}

func TestDedup_EscalationIsNeverSuppressed(t *testing.T) {
	s := newSink(plain(1)...)
	d := newDisp(t, s, 5*time.Minute)
	down := policy.LevelChanged{At: t0, From: config.LevelThrottle, To: config.LevelWarn, Direction: policy.Recover}
	d.Dispatch(t0, escalate(t0, config.LevelWarn))
	d.Dispatch(t0.Add(time.Second), policy.Recovered{At: t0})
	r := d.Dispatch(t0.Add(2*time.Second), escalate(t0, config.LevelWarn))
	if r.Suppressed != 0 || r.Queued != 1 {
		t.Errorf("second warn: %+v", r)
	}
	// throttle, back down to warn, throttle again inside the cooldown.
	d.Dispatch(t0.Add(3*time.Second), escalate(t0, config.LevelThrottle))
	d.Dispatch(t0.Add(4*time.Second), down)
	r = d.Dispatch(t0.Add(5*time.Second), escalate(t0, config.LevelThrottle))
	if r.Suppressed != 0 || r.Queued != 1 {
		t.Errorf("second throttle: %+v", r)
	}
	// the same escalation twice in a row is not hidden either.
	r = d.Dispatch(t0.Add(6*time.Second), escalate(t0, config.LevelThrottle))
	if r.Suppressed != 0 || r.Queued != 1 {
		t.Errorf("repeated throttle: %+v", r)
	}
	if d.Stats().Suppressed != 0 {
		t.Error("an escalation was suppressed")
	}
}

func TestMinLevel_FiltersPerOutput(t *testing.T) {
	s := newSink("{type: fake, min_level: throttle}", "{type: fake}")
	d := newDisp(t, s, 0)
	r := d.Dispatch(t0, escalate(t0, config.LevelWarn))
	if len(s.to(0)) != 0 || len(s.to(1)) != 1 || r.Filtered != 1 || r.Queued != 1 {
		t.Errorf("warn: %+v", r)
	}
	if got := d.Stats().Outputs[0].Filtered; got != 1 {
		t.Errorf("Stats.Filtered = %d, want 1", got)
	}
	d.Dispatch(t0, escalate(t0, config.LevelThrottle))
	if len(s.to(0)) != 1 || len(s.to(1)) != 2 {
		t.Errorf("after throttle: %d, %d", len(s.to(0)), len(s.to(1)))
	}
}

func TestMinLevel_SourceAlertUsesCurrentLevel(t *testing.T) {
	s := newSink("{type: fake, min_level: throttle}", "{type: fake}")
	d := newDisp(t, s, 0)
	d.Dispatch(t0, degraded(t0, "a"))
	if len(s.to(0)) != 0 || len(s.to(1)) != 1 {
		t.Errorf("at ok: %d, %d", len(s.to(0)), len(s.to(1)))
	}
}

func TestRecovery_AlwaysPassesAndForgetsItsAlert(t *testing.T) {
	s := newSink("{type: fake, min_level: poweroff}")
	d := newDisp(t, s, time.Hour)
	rec := []any{policy.Recovered{At: t0}, policy.SignalRestored{At: t0}, availability.SourceRestored{At: t0, Source: "a"}}
	d.Dispatch(t0, rec...)
	d.Dispatch(t0.Add(time.Second), rec...)
	st := d.Stats()
	if len(s.to(0)) != 6 || st.Outputs[0].Filtered != 0 || st.Suppressed != 0 {
		t.Errorf("recoveries: sent %d, %+v", len(s.to(0)), st)
	}

	// Alerts and the recoveries that clear them.
	s = newSink(plain(1)...)
	d = newDisp(t, s, time.Hour)
	pairs := []struct{ alert, recovery any }{
		{degraded(t0, "a"), availability.SourceRestored{At: t0, Source: "a"}},
		{policy.SignalLost{At: t0, Metrics: []string{"x"}}, policy.SignalRestored{At: t0}},
	}
	for _, p := range pairs {
		d.Dispatch(t0, p.alert)
		if r := d.Dispatch(t0.Add(time.Second), p.alert); r.Suppressed != 1 {
			t.Errorf("%T not suppressed", p.alert)
		}
		d.Dispatch(t0.Add(2*time.Second), p.recovery)
		if r := d.Dispatch(t0.Add(3*time.Second), p.alert); r.Queued != 1 {
			t.Errorf("%T not sent after %T", p.alert, p.recovery)
		}
	}
}

func TestRecovery_RestoringOneSourceKeepsOtherAlerts(t *testing.T) {
	s := newSink(plain(1)...)
	d := newDisp(t, s, time.Hour)
	d.Dispatch(t0, degraded(t0, "a"), degraded(t0, "b"))
	d.Dispatch(t0, availability.SourceRestored{At: t0, Source: "a"})
	r := d.Dispatch(t0, degraded(t0, "a"), degraded(t0, "b"))
	if r.Queued != 1 || r.Suppressed != 1 {
		t.Errorf("%+v", r)
	}
}

func TestRecovery_LatchClearedForgetsLatched(t *testing.T) {
	// Latched is never suppressed, so check that LatchCleared passes and
	// forgets without effect on other entries.
	s := newSink(plain(1)...)
	d := newDisp(t, s, time.Hour)
	d.Dispatch(t0, degraded(t0, "a"))
	r := d.Dispatch(t0, policy.LatchCleared{At: t0}, degraded(t0, "a"))
	if r.Queued != 1 || r.Suppressed != 1 {
		t.Errorf("%+v", r)
	}
}

func TestDedup_CriticalAlertsAreNeverSuppressed(t *testing.T) {
	s := newSink(plain(1)...)
	d := newDisp(t, s, time.Hour)
	crit := []any{policy.PoweroffStart{At: t0}, policy.PoweroffAbort{At: t0}, policy.Latched{At: t0}}
	d.Dispatch(t0, crit...)
	d.Dispatch(t0.Add(time.Second), crit...)
	if n := len(s.to(0)); n != 6 {
		t.Errorf("sent %d, want 6", n)
	}
	if d.Stats().Suppressed != 0 {
		t.Error("something was suppressed")
	}
}

func TestDispatch_FullOutputNeverAffectsOthers(t *testing.T) {
	s := newSink(plain(2)...)
	s.full[0] = true
	d := newDisp(t, s, 0)
	for i := range 1000 {
		d.Dispatch(t0.Add(time.Duration(i)*time.Second), degraded(t0, fmt.Sprint("s", i)))
	}
	st := d.Stats()
	if st.Outputs[0].Dropped != 1000 || st.Outputs[1].Dropped != 0 || st.Outputs[1].Queued != 1000 {
		t.Errorf("stats = %+v", st)
	}
	if len(s.to(1)) != 1000 {
		t.Errorf("output 1 got %d", len(s.to(1)))
	}
}

type fakeExecutor struct{ order *[]string }

func (e fakeExecutor) Apply(_ any) { *e.order = append(*e.order, "executor") }

func TestDispatch_NotifyBeforeAct(t *testing.T) {
	s := newSink(plain(3)...)
	var order []string
	s.order = &order
	d := newDisp(t, s, 0)
	ev := escalate(t0, config.LevelPause)
	d.Dispatch(t0, ev)
	fakeExecutor{&order}.Apply(ev)
	if fmt.Sprint(order) != "[emit 0 emit 1 emit 2 executor]" {
		t.Errorf("order = %v", order)
	}
}

func TestDispatch_PoweroffStartIsAnnouncedWithABlockedOutput(t *testing.T) {
	s := newSink(plain(3)...)
	s.full[1] = true // a blocked output refuses the event
	d := newDisp(t, s, 0)
	r := d.Dispatch(t0, policy.PoweroffStart{At: t0, Countdown: time.Minute})
	if r.Queued != 2 || r.Dropped != 1 || len(s.to(0)) != 1 || len(s.to(2)) != 1 {
		t.Errorf("%+v", r)
	}
}

func TestNew_InvalidMinLevelIsAConfigError(t *testing.T) {
	s := newSink("{type: fake}", "{type: fake, min_level: nope}", "{type: fake, min_level: poweroff}")
	_, err := dispatch.New(s, dispatch.Options{})
	var es config.Errors
	if !errors.As(err, &es) || len(es) != 1 {
		t.Fatalf("err = %v", err)
	}
	if es[0].Path != "outputs[1].min_level" {
		t.Errorf("path = %q", es[0].Path)
	}
	for _, l := range config.LevelOrder {
		if !contains(es[0].Message, string(l)) {
			t.Errorf("message %q does not name %s", es[0].Message, l)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestNew_BadYAMLBlockIsAnError(t *testing.T) {
	_, err := dispatch.New(newSink("{type: ["), dispatch.Options{})
	var es config.Errors
	if !errors.As(err, &es) || es[0].Path != "outputs[0]" {
		t.Errorf("err = %v", err)
	}
}

func TestNew_NegativeCooldown(t *testing.T) {
	_, err := dispatch.New(newSink(), dispatch.Options{Cooldown: -1})
	if !errors.Is(err, dispatch.ErrBadOptions) {
		t.Errorf("err = %v", err)
	}
}

func TestDispatch_IsDeterministic(t *testing.T) {
	run := func() []call {
		s := newSink("{type: fake, min_level: throttle}", "{type: fake}")
		d := newDisp(t, s, time.Minute)
		for i := range 50 {
			at := t0.Add(time.Duration(i) * 20 * time.Second)
			d.Dispatch(at, degraded(at, fmt.Sprint("s", i%3)), escalate(at, config.LevelName([]string{"warn", "throttle"}[i%2])), policy.Recovered{At: at})
		}
		return s.calls
	}
	a, b := run(), run()
	if len(a) == 0 || fmt.Sprint(a) != fmt.Sprint(b) {
		t.Error("two dispatchers sent different events")
	}
}

func TestDedup_MemoryStaysBounded(t *testing.T) {
	s := newSink(plain(1)...)
	d := newDisp(t, s, time.Minute)
	for i := range 100000 {
		at := t0.Add(time.Duration(i) * time.Second)
		d.Dispatch(at, degraded(at, fmt.Sprint("s", i)))
	}
	if n := dispatch.TrackedKeys(d); n > 62 {
		t.Errorf("%d keys held, want about 60", n)
	}
}

func TestDispatch_ConcurrentUse(t *testing.T) {
	s := newSink(plain(2)...)
	d := newDisp(t, s, time.Minute)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				d.Dispatch(t0.Add(time.Duration(i)*time.Second), degraded(t0, fmt.Sprint("s", g, i)))
				_ = d.Stats()
			}
		}()
	}
	wg.Wait()
	if st := d.Stats(); st.Outputs[0].Queued != 1600 {
		t.Errorf("Queued = %d", st.Outputs[0].Queued)
	}
}
