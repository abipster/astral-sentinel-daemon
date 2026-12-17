package policy

import (
	"errors"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
)

// Scenario Outline: Each ladder level is reached by its rule.
func TestLadder_EachLevelIsReachedByItsRule(t *testing.T) {
	cfg := preset(t)
	tests := []struct {
		amps      float64
		t         int
		level     config.LevelName
		ruleLevel config.LevelName
		ruleAbove float64
	}{
		{8.6, 1, config.LevelWarn, config.LevelWarn, 8.5},
		{9.1, 2, config.LevelThrottle, config.LevelThrottle, 9.0},
		{9.1, 8, config.LevelLockClocks, config.LevelLockClocks, 9.0}, // at throttle, dwell starts t=3
		{9.6, 1, config.LevelLockClocks, config.LevelLockClocks, 9.5},
		{9.6, 12, config.LevelPause, config.LevelPause, 9.2}, // at lock_clocks, dwell starts t=2
		{10.6, 1, config.LevelPause, config.LevelPause, 10.5},
		{9.6, 28, config.LevelPoweroff, config.LevelPoweroff, 9.5}, // at pause, dwell starts t=13
		{12.5, 1, config.LevelPoweroff, config.LevelPoweroff, 12.0},
	}
	for _, tc := range tests {
		t.Run(string(tc.level), func(t *testing.T) {
			tr := presetTrace(t)
			ev := tr.hold(0, tc.t, pin(tc.amps))
			tr.wantLevel(tc.t, tc.level)
			if tc.t > 0 && tr.levels[tc.t-1] == tc.level {
				t.Errorf("level %q already reached at t=%d", tc.level, tc.t-1)
			}
			changes := eventsOf[LevelChanged](ev)
			last := changes[len(changes)-1]
			want := ruleIndex(t, cfg, tc.ruleLevel, tc.ruleAbove)
			if last.To != tc.level || last.Rule == nil || last.Rule.Index != want {
				t.Fatalf("last LevelChanged = %+v, want To %q by rule %d", last, tc.level, want)
			}
			if last.Direction != Escalate || last.Metric != MetricPinCurrentMax || last.Value != tc.amps {
				t.Errorf("LevelChanged = %+v, want escalate on %s = %v", last, MetricPinCurrentMax, tc.amps)
			}
			if !last.At.Equal(at(tc.t)) {
				t.Errorf("LevelChanged.At = %v, want t=%d", last.At, tc.t)
			}
		})
	}
}

// Fast paths skip levels with one LevelChanged.
func TestLadder_FastPathSkipsLevelsInOneChange(t *testing.T) {
	tr := presetTrace(t)
	ev := tr.hold(0, 1, pin(10.6))
	changes := eventsOf[LevelChanged](ev)
	if len(changes) != 1 || changes[0].From != LevelOK || changes[0].To != config.LevelPause {
		t.Fatalf("LevelChanged = %+v, want one ok -> pause", changes)
	}
}

// Scenario: Power-off carries the right countdown.
func TestPoweroff_CarriesTheRightCountdown(t *testing.T) {
	tests := []struct {
		name      string
		amps      float64
		t         int
		countdown time.Duration
		hardTrip  bool
	}{
		{"hard trip", 12.5, 1, 10 * time.Second, true},
		{"normal", 9.6, 28, 60 * time.Second, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := presetTrace(t)
			ev := tr.hold(0, tc.t, pin(tc.amps))
			starts := eventsOf[PoweroffStart](ev)
			if len(starts) != 1 {
				t.Fatalf("got %d PoweroffStart, want 1", len(starts))
			}
			s := starts[0]
			if !s.At.Equal(at(tc.t)) || s.Countdown != tc.countdown || s.HardTrip != tc.hardTrip || s.Armed {
				t.Errorf("PoweroffStart = %+v, want At t=%d, Countdown %v, HardTrip %v, Armed false",
					s, tc.t, tc.countdown, tc.hardTrip)
			}
			if s.Rule.Level != config.LevelPoweroff {
				t.Errorf("PoweroffStart.Rule = %+v, want a poweroff rule", s.Rule)
			}
			st := tr.e.State()
			if st.Countdown == nil || st.Countdown.Duration != tc.countdown || !st.Countdown.Start.Equal(at(tc.t)) {
				t.Errorf("State().Countdown = %+v, want the started countdown", st.Countdown)
			}
		})
	}
}

// Armed is passed through from settings.
func TestPoweroff_ArmedIsPassedThrough(t *testing.T) {
	cfg := preset(t)
	cfg.Settings.Poweroff.Armed = true
	tr := newTrace(t, cfg)
	ev := tr.hold(0, 1, pin(12.5))
	if s := eventsOf[PoweroffStart](ev); len(s) != 1 || !s[0].Armed {
		t.Fatalf("PoweroffStart = %+v, want Armed true", s)
	}
}

// When two power-off rules fire on the same Step, the hard trip wins.
func TestPoweroff_HardTripWinsOverNormalRule(t *testing.T) {
	cfg := preset(t)
	tr := newTrace(t, cfg)
	toPause(tr)
	// 9.6 A holds the at-pause rule from t=13; 12.5 A from t=27 adds the
	// hard trip, and both fire at t=28.
	tr.hold(13, 26, pin(9.6))
	ev := tr.hold(27, 28, pin(12.5))
	s := eventsOf[PoweroffStart](ev)
	if len(s) != 1 || !s[0].HardTrip || s[0].Rule.Index != ruleIndex(t, cfg, config.LevelPoweroff, 12.0) {
		t.Fatalf("PoweroffStart = %+v, want the hard trip", s)
	}
}

// A hard trip that fires while a normal countdown runs replaces it with the
// shorter hard-trip countdown: a second PoweroffStart, with no abort and no
// level change.
func TestPoweroff_HardTripShortensARunningCountdown(t *testing.T) {
	cfg := preset(t)
	tr := newTrace(t, cfg)
	next := toCountdown(tr)                 // 60 s countdown from t=28
	ev := tr.hold(next, next+10, pin(12.5)) // the hard trip fires at t=30
	s := eventsOf[PoweroffStart](ev)
	if len(s) != 1 || !s[0].At.Equal(at(30)) || !s[0].HardTrip || s[0].Countdown != 10*time.Second ||
		s[0].Rule.Index != ruleIndex(t, cfg, config.LevelPoweroff, 12.0) {
		t.Fatalf("PoweroffStart = %+v, want one hard trip of 10s at t=30", s)
	}
	if n := len(eventsOf[PoweroffAbort](ev)) + len(eventsOf[LevelChanged](ev)); n != 0 {
		t.Errorf("got %d PoweroffAbort or LevelChanged, want none", n)
	}
	c := tr.e.State().Countdown
	if c == nil || !c.Start.Equal(at(30)) || c.Duration != 10*time.Second || !c.HardTrip {
		t.Errorf("Countdown = %+v, want the hard trip from t=30", c)
	}
}

// A hard trip never lengthens a countdown that ends sooner.
func TestPoweroff_HardTripKeepsAShorterCountdown(t *testing.T) {
	tr := presetTrace(t)
	next := toCountdown(tr) // 60 s countdown from t=28, ends at t=88
	tr.hold(next, 77, pin(9.6))
	ev := tr.hold(78, 80, pin(12.5)) // fires at t=79: 79+10 s is after t=88
	if n := len(eventsOf[PoweroffStart](ev)); n != 0 {
		t.Errorf("got %d PoweroffStart, want none", n)
	}
	if c := tr.e.State().Countdown; c == nil || !c.Start.Equal(at(28)) || c.HardTrip {
		t.Errorf("Countdown = %+v, want the normal one from t=28", c)
	}
}

// Scenario: Spread rule needs its and condition.
func TestSpreadRule_NeedsItsAndCondition(t *testing.T) {
	cfg := preset(t)
	spreadRule := ruleIndex(t, cfg, config.LevelThrottle, 3.0)
	pins := pinsAt(8.9, 5.5, 5.5, 5.5, 5.5, 5.5)
	tests := []struct {
		name  string
		vals  map[string]float64
		level config.LevelName
	}{
		{"power 250 W", with(pins, "gpu.power", 250), config.LevelThrottle},
		{"power 150 W", with(pins, "gpu.power", 150), config.LevelWarn},
		{"power absent", pins, config.LevelWarn},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := presetTrace(t)
			ev := tr.hold(0, 2, tc.vals)
			tr.wantLevel(2, tc.level)
			if tc.level != config.LevelThrottle {
				return
			}
			tr.wantLevel(1, config.LevelWarn)
			changes := eventsOf[LevelChanged](ev)
			last := changes[len(changes)-1]
			if last.Rule == nil || last.Rule.Index != spreadRule || last.Metric != MetricPinSpread {
				t.Errorf("LevelChanged = %+v, want the spread rule %d", last, spreadRule)
			}
			if math.Abs(last.Value-3.4) > 1e-9 {
				t.Errorf("LevelChanged.Value = %v, want spread 3.4", last.Value)
			}
		})
	}
}

// Scenario: Dwell not met means no escalation.
func TestDwell_NotMetMeansNoEscalation(t *testing.T) {
	tr := presetTrace(t)
	for s, a := range []float64{9.1, 9.1, 8.2, 9.1, 9.1} {
		tr.tick(s, pin(a))
	}
	tr.wantLevel(4, config.LevelWarn)
	tr.tick(5, pin(9.1))
	tr.wantLevel(5, config.LevelThrottle)
}

// throttleAt drives a preset trace to throttle with a 9.1 A pin from tick
// start (warn at start+1, throttle at start+2) and returns the next tick.
func throttleAt(tr *trace, start int) int {
	tr.t.Helper()
	tr.hold(start, start+2, pin(9.1))
	tr.wantLevel(start+2, config.LevelThrottle)
	return start + 3
}

// Scenario: Recovery steps down one level per window.
func TestRecovery_StepsDownOneLevelPerWindow(t *testing.T) {
	tr := presetTrace(t)
	throttleAt(tr, -3) // throttle at t=-1
	ev := tr.hold(0, 130, pin(7.5))
	tr.wantLevel(59, config.LevelThrottle)
	tr.wantLevel(60, config.LevelWarn)
	tr.wantLevel(119, config.LevelWarn)
	tr.wantLevel(120, LevelOK)

	rec := eventsOf[Recovered](ev)
	if len(rec) != 1 || !rec[0].At.Equal(at(120)) {
		t.Errorf("Recovered = %+v, want one at t=120", rec)
	}
	changes := eventsOf[LevelChanged](ev)
	if len(changes) != 2 || changes[0].Direction != Recover || changes[0].Rule != nil ||
		changes[0].Metric != MetricPinCurrentMax || changes[0].Value != 7.5 {
		t.Errorf("LevelChanged = %+v, want two recovery steps on %s", changes, MetricPinCurrentMax)
	}
}

// Readings between below and the lowest above hold the level and restart
// the calm window.
func TestRecovery_HysteresisBandClearsTheCalmTimer(t *testing.T) {
	tr := presetTrace(t)
	throttleAt(tr, -3)
	tr.hold(0, 29, pin(7.5))
	tr.tick(30, pin(8.2))
	tr.hold(31, 95, pin(7.5))
	tr.wantLevel(30, config.LevelThrottle)
	tr.wantLevel(60, config.LevelThrottle)
	tr.wantLevel(90, config.LevelThrottle)
	tr.wantLevel(91, config.LevelWarn) // calm again from t=31
}

// Recovery does not step below a level whose rule still holds. With the
// preset, the spread rule holds throttle while gpu.pin_current_max is under
// recovery's 8.0 A; stepping down anyway would flap every window and latch
// after three cycles.
func TestRecovery_HeldWhileARuleForTheLevelHolds(t *testing.T) {
	tr := presetTrace(t)
	spread := with(pinsAt(7.5, 4.0, 7.0, 7.0, 7.0, 7.0), "gpu.power", 250) // spread 3.5 A, max 7.5 A
	ev := tr.hold(0, 400, spread)
	tr.wantLevel(2, config.LevelThrottle)
	tr.wantLevel(400, config.LevelThrottle)
	if n := len(eventsOf[LevelChanged](ev)); n != 1 {
		t.Errorf("got %d LevelChanged, want the one escalation", n)
	}
	if n := len(eventsOf[Latched](ev)); n != 0 {
		t.Errorf("got %d Latched, want none", n)
	}

	// Once the rule stops holding, the calm window starts from there.
	quiet := with(pinsAt(7.5, 4.0, 7.0, 7.0, 7.0, 7.0), "gpu.power", 150)
	tr.hold(401, 461, quiet)
	tr.wantLevel(460, config.LevelThrottle)
	tr.wantLevel(461, config.LevelWarn)
}

// Scenario: Latch after 3 trips in 24 h.
func TestLatch_AfterThreeTripsIn24h(t *testing.T) {
	tr := presetTrace(t)
	trip := func(start int) []Event {
		next := throttleAt(tr, start)
		return tr.hold(next, next+120, pin(7.5)) // full recovery to ok
	}
	trip(hours(0))
	trip(hours(10))
	tr.wantLevel(hours(10)+123, LevelOK)

	start := hours(20)
	next := throttleAt(tr, start)
	latched := eventsOf[Latched](tr.events)
	if len(latched) != 1 || !latched[0].At.Equal(at(start+2)) || latched[0].Trips != 3 || latched[0].Window != 24*time.Hour {
		t.Fatalf("Latched = %+v, want one on the third trip at t=%d", latched, start+2)
	}
	if !tr.e.State().Latched {
		t.Fatal("State().Latched = false after the third trip")
	}

	recoveredBefore := len(eventsOf[Recovered](tr.events))
	calm := tr.hold(next, next+199, pin(7.5))
	tr.wantLevel(next+199, config.LevelThrottle)
	if n := len(eventsOf[Recovered](calm)) + len(eventsOf[LevelChanged](calm)); n != 0 {
		t.Errorf("got %d recovery events while latched, want none", n)
	}
	if n := len(eventsOf[Recovered](tr.events)); n != recoveredBefore {
		t.Errorf("Recovered emitted while latched")
	}

	cleared := tr.call(next+200, (*Engine).ClearLatch)
	if c := eventsOf[LatchCleared](cleared); len(c) != 1 || !c[0].At.Equal(at(next+200)) {
		t.Fatalf("ClearLatch events = %+v, want one LatchCleared", cleared)
	}
	tr.tick(next+201, pin(7.5))
	tr.wantLevel(next+201, config.LevelWarn)
}

// Trips outside the latch window do not latch.
func TestLatch_TripsOutsideTheWindowDoNotLatch(t *testing.T) {
	tr := presetTrace(t)
	for _, h := range []int{0, 10, 25} {
		next := throttleAt(tr, hours(h))
		tr.hold(next, next+120, pin(7.5))
	}
	if n := len(eventsOf[Latched](tr.events)); n != 0 || tr.e.State().Latched {
		t.Fatalf("latched after trips at 0, 10 h and 25 h")
	}
}

// A fast path from ok to pause counts as one trip; a latched engine at pause
// recovers to throttle and no lower.
func TestLatch_FloorIsThrottleFromHigherLevels(t *testing.T) {
	cfg := preset(t)
	cfg.Settings.Latch.Trips = 1
	tr := newTrace(t, cfg)
	tr.hold(0, 1, pin(10.6))
	tr.wantLevel(1, config.LevelPause)
	if !tr.e.State().Latched {
		t.Fatal("one trip with latch.trips 1 did not latch")
	}
	tr.hold(2, 400, pin(7.5))
	tr.wantLevel(61, config.LevelPause) // calm from t=2
	tr.wantLevel(62, config.LevelLockClocks)
	tr.wantLevel(122, config.LevelThrottle)
	tr.wantLevel(400, config.LevelThrottle)
}

// ClearLatch when not latched does nothing visible.
func TestLatch_ClearWhenNotLatchedEmitsNothing(t *testing.T) {
	tr := presetTrace(t)
	if ev := tr.call(0, (*Engine).ClearLatch); len(ev) != 0 {
		t.Fatalf("ClearLatch on an unlatched engine = %+v, want no events", ev)
	}
}

// Scenario: Missing metric never escalates to power-off.
func TestMissingMetric_NeverEscalatesToPoweroff(t *testing.T) {
	tr := presetTrace(t)
	next := toPause(tr)
	tr.hold(next, 22, pin(9.6)) // 10 s at pause, short of the 15 s dwell

	lost := tr.hold(23, 82, none)
	if n := len(eventsOf[PoweroffStart](tr.events)); n != 0 {
		t.Fatalf("got %d PoweroffStart with readings missing", n)
	}
	tr.wantLevel(82, config.LevelPause)
	sl := eventsOf[SignalLost](lost)
	if len(sl) != 1 || !sl[0].At.Equal(at(23)) {
		t.Fatalf("SignalLost = %+v, want one at t=23", sl)
	}
	if want := []string{MetricPinCurrentMax, MetricPinSpread}; !reflect.DeepEqual(sl[0].Metrics, want) {
		t.Errorf("SignalLost.Metrics = %v, want %v", sl[0].Metrics, want)
	}

	back := tr.hold(83, 98, pin(9.6))
	if r := eventsOf[SignalRestored](back); len(r) != 1 || !r[0].At.Equal(at(83)) {
		t.Errorf("SignalRestored = %+v, want one at t=83", r)
	}
	if got := firstAt(back, func(PoweroffStart) bool { return true }); got != 98 {
		t.Errorf("PoweroffStart at t=%d, want t=98 (fresh 15 s dwell from t=83)", got)
	}
}

// No SignalLost while the level is ok and no rule holds.
func TestSignalLost_NotReportedWhenIdle(t *testing.T) {
	tr := presetTrace(t)
	tr.hold(0, 3, pin(7.0))
	if ev := tr.hold(4, 6, none); len(ev) != 0 {
		t.Fatalf("events at ok with no rule holding = %+v, want none", ev)
	}
}

// Scenario: Signal lost during a countdown aborts it.
func TestSignalLost_DuringACountdownAbortsIt(t *testing.T) {
	tr := presetTrace(t)
	next := toCountdown(tr)
	ev := tr.tick(next, none)
	ab := eventsOf[PoweroffAbort](ev)
	if len(ab) != 1 || ab[0].Reason != ReasonSignalLost || !ab[0].At.Equal(at(next)) {
		t.Fatalf("PoweroffAbort = %+v, want one signal_lost", ab)
	}
	tr.wantLevel(next, config.LevelPause)
	if tr.e.State().Countdown != nil {
		t.Error("countdown still set after the abort")
	}
	ch := eventsOf[LevelChanged](ev)
	if len(ch) != 1 || ch[0].From != config.LevelPoweroff || ch[0].To != config.LevelPause || ch[0].Direction != Recover {
		t.Errorf("LevelChanged = %+v, want poweroff -> pause", ch)
	}
}

// A countdown with the pins below every power-off threshold aborts as
// recovered; a pin still above one keeps it.
func TestCountdown_AbortsAsRecoveredWhenNoRuleHolds(t *testing.T) {
	tr := presetTrace(t)
	next := toCountdown(tr)
	if ev := tr.tick(next, pin(9.6)); len(ev) != 0 {
		t.Fatalf("events while the countdown holds = %+v, want none", ev)
	}
	ev := tr.tick(next+1, pin(9.4))
	if ab := eventsOf[PoweroffAbort](ev); len(ab) != 1 || ab[0].Reason != ReasonRecovered {
		t.Fatalf("PoweroffAbort = %+v, want recovered", ab)
	}
	tr.wantLevel(next+1, config.LevelPause)
}

// Scenario: A missing reading is never 0.
func TestMissingReading_IsNeverZero(t *testing.T) {
	tr := presetTrace(t)
	throttleAt(tr, -3)
	ev := tr.hold(0, 300, none)
	tr.wantLevel(300, config.LevelThrottle)
	if n := len(eventsOf[Recovered](ev)) + len(eventsOf[LevelChanged](ev)); n != 0 {
		t.Fatalf("got %d level events with readings absent, want none", n)
	}

	five := pinsAt(1, 1, 1, 1, 1)
	if _, ok := Derive(readingsAt(t0, five))[MetricPinCurrentMax]; ok {
		t.Error("a partial set of five pins gave gpu.pin_current_max")
	}
}

// Scenario: A stale sample is ignored.
func TestStaleSample_IsIgnored(t *testing.T) {
	nan, inf := math.NaN(), math.Inf(1)
	tests := []struct {
		name  string
		amps  float64
		shift time.Duration // At = now + shift
	}{
		{"stale 5 s", 12.5, -5 * time.Second},
		{"future", 12.5, time.Second},
		{"NaN", nan, 0},
		{"Inf", inf, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := presetTrace(t)
			for s := 0; s <= 5; s++ {
				tr.stepWith(s, readingsAt(at(s).Add(tc.shift), pin(tc.amps)))
			}
			if len(tr.events) != 0 || tr.e.State().Level != LevelOK {
				t.Fatalf("events = %+v, level %q; want nothing", tr.events, tr.e.State().Level)
			}
			for i, d := range tr.e.st.dwells {
				if d.on {
					t.Errorf("rule %d holds on an unknown reading", i)
				}
			}
		})
	}

	t.Run("stale calm does not recover", func(t *testing.T) {
		tr := presetTrace(t)
		throttleAt(tr, -3)
		for s := 0; s <= 120; s++ {
			tr.stepWith(s, readingsAt(at(s).Add(-5*time.Second), pin(7.0)))
		}
		tr.wantLevel(120, config.LevelThrottle)
	})

	t.Run("at the stale limit is known", func(t *testing.T) {
		tr := presetTrace(t)
		for s := 0; s <= 1; s++ {
			tr.stepWith(s, readingsAt(at(s).Add(-DefaultStaleAfter), pin(8.6)))
		}
		tr.wantLevel(1, config.LevelWarn)
	})
}

// Scenario: Cancel holds off the countdown.
func TestCancel_HoldsOffTheCountdown(t *testing.T) {
	tr := presetTrace(t)
	c := toCountdown(tr)
	tr.hold(c, c+9, pin(9.6))
	c += 10

	ev := tr.call(c, (*Engine).Cancel)
	ab := eventsOf[PoweroffAbort](ev)
	if len(ab) != 1 || ab[0].Reason != ReasonCancelled {
		t.Fatalf("Cancel events = %+v, want PoweroffAbort cancelled", ev)
	}
	tr.wantLevel(c, config.LevelPause)
	holdoff := 10 * time.Minute
	if st := tr.e.State(); !st.HoldoffUntil.Equal(at(c).Add(holdoff)) || st.Countdown != nil {
		t.Fatalf("State() = %+v, want hold-off until c+10m and no countdown", st)
	}

	end := c + int(holdoff/time.Second)
	during := tr.hold(c+1, end-1, pin(9.6))
	if n := len(eventsOf[PoweroffStart](during)); n != 0 {
		t.Fatalf("got %d PoweroffStart during the hold-off", n)
	}
	tr.wantLevel(end-1, config.LevelPause)

	after := tr.tick(end, pin(9.6))
	if s := eventsOf[PoweroffStart](after); len(s) != 1 || !s[0].At.Equal(at(end)) {
		t.Fatalf("events at c+10m = %+v, want one PoweroffStart", after)
	}
}

// Cancel with no countdown does nothing.
func TestCancel_WithoutACountdownDoesNothing(t *testing.T) {
	tr := presetTrace(t)
	tr.hold(0, 12, pin(9.6))
	if ev := tr.call(13, (*Engine).Cancel); len(ev) != 0 {
		t.Fatalf("Cancel = %+v, want no events", ev)
	}
	if !tr.e.State().HoldoffUntil.IsZero() {
		t.Error("Cancel without a countdown set a hold-off")
	}
}

// Scenario: The executor ends a countdown on its own.
func TestCountdownEnded_AbortsWithoutHoldoff(t *testing.T) {
	for _, reason := range []string{ReasonSignalLost, ReasonRecovered, "action_failed"} {
		t.Run(reason, func(t *testing.T) {
			tr := presetTrace(t)
			e := toCountdown(tr) // the 9.6 A pin keeps holding the poweroff rule
			ev := tr.call(e, func(en *Engine, now time.Time) []Event { return en.CountdownEnded(now, reason) })
			ab := eventsOf[PoweroffAbort](ev)
			if len(ab) != 1 || ab[0].Reason != reason || !ab[0].At.Equal(at(e)) {
				t.Fatalf("CountdownEnded events = %+v, want PoweroffAbort %s", ev, reason)
			}
			st := tr.e.State()
			if st.Level != config.LevelPause || st.Countdown != nil || !st.HoldoffUntil.IsZero() {
				t.Fatalf("State() = %+v, want pause, no countdown, no hold-off", st)
			}
			// A fresh 15 s dwell from the next Step, then a new countdown.
			again := tr.hold(e+1, e+16, pin(9.6))
			if got := firstAt(again, func(PoweroffStart) bool { return true }); got != e+16 {
				t.Errorf("new PoweroffStart at t=%d, want t=%d", got, e+16)
			}
		})
	}
}

// CountdownEnded with no countdown is a no-op.
func TestCountdownEnded_WithoutACountdownDoesNothing(t *testing.T) {
	tr := presetTrace(t)
	toPause(tr)
	before := tr.e.State()
	if ev := tr.e.CountdownEnded(at(13), ReasonSignalLost); len(ev) != 0 {
		t.Fatalf("CountdownEnded = %+v, want no events", ev)
	}
	if after := tr.e.State(); !reflect.DeepEqual(before, after) {
		t.Errorf("State changed: %+v -> %+v", before, after)
	}
}

// Scenario: Thresholds come from config.
func TestThresholds_ComeFromConfig(t *testing.T) {
	cfg := preset(t)
	cfg.Rules = []config.Rule{{Metric: MetricPinCurrentMax, Above: 5.0, For: 3 * time.Second, Level: config.LevelThrottle}}
	cfg.Settings.Recovery = config.Recovery{Metric: MetricPinCurrentMax, Below: 4.0, Window: 30 * time.Second}
	all := func(a float64) map[string]float64 { return pinsAt(a, a, a, a, a, a) }

	tr := newTrace(t, cfg)
	tr.hold(0, 3, all(5.1))
	tr.wantLevel(2, LevelOK)
	tr.wantLevel(3, config.LevelThrottle)

	// 4.0 A is not below 4.0 A: it holds the level.
	tr.hold(4, 40, all(4.0))
	tr.wantLevel(40, config.LevelThrottle)

	tr.hold(41, 71, all(3.9))
	tr.wantLevel(70, config.LevelThrottle)
	tr.wantLevel(71, config.LevelWarn)
}

// Scenario: Pure and deterministic.
func TestPureAndDeterministic(t *testing.T) {
	run := func() []Event {
		tr := presetTrace(t)
		amps := []float64{7, 8.6, 9.1, 9.6, 12.5, 7.5, 10.6, 9.6, 7.0}
		for s := 0; s < 400; s++ {
			v := pin(amps[(s/9)%len(amps)])
			if s%37 == 0 {
				v = none
			}
			tr.tick(s, with(v, "gpu.power", float64(150+s%200)))
			if s == 200 {
				tr.call(s, (*Engine).Cancel)
			}
		}
		return tr.events
	}
	a, b := run(), run()
	if len(a) == 0 || !reflect.DeepEqual(a, b) {
		t.Fatalf("two runs differ or are empty: %d vs %d events", len(a), len(b))
	}
}

// A now earlier than the last Step is ignored.
func TestStep_EarlierNowIsIgnored(t *testing.T) {
	tr := presetTrace(t)
	tr.hold(0, 5, pin(9.1))
	before := tr.e.State()
	if ev := tr.e.Step(at(1), readingsAt(at(1), pin(12.5))); ev != nil {
		t.Fatalf("Step back in time = %+v, want nil", ev)
	}
	if after := tr.e.State(); !reflect.DeepEqual(before, after) {
		t.Errorf("State changed: %+v -> %+v", before, after)
	}
	// The same now again is processed.
	if ev := tr.e.Step(at(5), readingsAt(at(5), pin(9.1))); ev != nil {
		t.Errorf("repeated Step = %+v, want no events", ev)
	}
}

// Step never panics on empty or nil readings.
func TestStep_EmptyReadings(t *testing.T) {
	tr := presetTrace(t)
	if ev := tr.e.Step(t0, nil); len(ev) != 0 {
		t.Errorf("Step(nil) = %+v", ev)
	}
	if ev := tr.e.Step(t0, Readings{}); len(ev) != 0 {
		t.Errorf("Step(empty) = %+v", ev)
	}
}

func TestNew_Errors(t *testing.T) {
	if _, err := New(nil, DefaultOptions()); err == nil {
		t.Error("New(nil) = nil error")
	}
	bad := preset(t)
	bad.Rules[0].Level = "nope"
	var verr config.Errors
	if _, err := New(bad, DefaultOptions()); !errors.As(err, &verr) {
		t.Errorf("New(invalid) = %v, want config.Errors", err)
	}
	for _, d := range []time.Duration{0, -time.Second} {
		if _, err := New(preset(t), Options{StaleAfter: d}); !errors.Is(err, ErrBadOptions) {
			t.Errorf("New(StaleAfter %v) = %v, want ErrBadOptions", d, err)
		}
	}
}

// The engine keeps its own copy of the rules.
func TestNew_CopiesTheRules(t *testing.T) {
	cfg := preset(t)
	tr := newTrace(t, cfg)
	for i := range cfg.Rules {
		cfg.Rules[i].Above = 1000
		for j := range cfg.Rules[i].And {
			cfg.Rules[i].And[j].Above = 1000
		}
	}
	tr.hold(0, 1, pin(8.6))
	tr.wantLevel(1, config.LevelWarn)
}

// State returns a copy: changing it does not change the engine.
func TestState_IsACopy(t *testing.T) {
	tr := presetTrace(t)
	toCountdown(tr)
	st := tr.e.State()
	st.Countdown.Duration = 0
	if tr.e.State().Countdown.Duration == 0 {
		t.Fatal("State().Countdown aliases the engine's countdown")
	}
}

func TestEvents_TimeIsAt(t *testing.T) {
	ev := []Event{
		LevelChanged{At: t0}, Recovered{At: t0}, Latched{At: t0}, LatchCleared{At: t0},
		PoweroffStart{At: t0}, PoweroffAbort{At: t0}, SignalLost{At: t0}, SignalRestored{At: t0},
	}
	for _, e := range ev {
		e.event()
		if !e.Time().Equal(t0) {
			t.Errorf("%T.Time() = %v", e, e.Time())
		}
	}
}
