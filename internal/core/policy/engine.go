package policy

import (
	"fmt"
	"slices"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
)

// Engine is the policy engine. Create it with New.
type Engine struct {
	rules    []config.Rule
	settings config.Settings
	opt      Options
	// ladder lists every metric a rule or recovery reads, sorted.
	ladder []string
	st     state
}

// state is everything the engine remembers between calls, kept in one place
// so that it can be persisted later.
type state struct {
	// last is the now of the last Step; stepped is false before the first.
	last    time.Time
	stepped bool

	// level is the current level rank, 0 (ok) to 5 (poweroff).
	level int
	// dwells holds one dwell per rule, in config order.
	dwells []dwell
	// anyHolding is true when a rule held at the last Step.
	anyHolding bool
	// calm runs while the recovery metric stays below its threshold.
	calm dwell

	trips   []time.Time
	latched bool

	// countdown is set while level is poweroff.
	countdown    *Countdown
	holdoffUntil time.Time

	// known records which ladder metrics were known at the last Step, lost
	// those reported in a SignalLost and not restored since.
	known map[string]bool
	lost  map[string]bool
}

// New returns an engine at level ok for cfg. It returns the config.Validate
// error for an invalid config, and ErrBadOptions when opt.StaleAfter is not
// greater than 0. The engine keeps its own copy of the rules.
func New(cfg *config.Config, opt Options) (*Engine, error) {
	if err := config.Validate(cfg); err != nil {
		return nil, err
	}
	if opt.StaleAfter <= 0 {
		return nil, fmt.Errorf("%w: StaleAfter must be greater than 0", ErrBadOptions)
	}
	rules := make([]config.Rule, len(cfg.Rules))
	for i, r := range cfg.Rules {
		r.And = slices.Clone(r.And)
		rules[i] = r
	}
	return &Engine{
		rules:    rules,
		settings: cfg.Settings,
		opt:      opt,
		ladder:   ladderMetrics(rules, cfg.Settings.Recovery.Metric),
		st: state{
			dwells: make([]dwell, len(rules)),
			known:  map[string]bool{},
			lost:   map[string]bool{},
		},
	}, nil
}

func ladderMetrics(rules []config.Rule, recovery string) []string {
	ms := []string{recovery}
	for _, r := range rules {
		for _, c := range conditions(r) {
			ms = append(ms, c.Metric)
		}
	}
	slices.Sort(ms)
	return slices.Compact(ms)
}

// State returns a snapshot of the engine.
func (e *Engine) State() State {
	s := State{
		Level:        levelName(e.st.level),
		Latched:      e.st.latched,
		HoldoffUntil: e.st.holdoffUntil,
	}
	if e.st.countdown != nil {
		c := *e.st.countdown
		s.Countdown = &c
	}
	return s
}

// Step advances the engine to now with the latest readings r and returns
// what changed. It is the only way time moves for the rules. A now earlier
// than the last Step is ignored and returns no events. Readings that are not
// known at now (see Known) are treated as absent.
func (e *Engine) Step(now time.Time, r Readings) []Event {
	if e.st.stepped && now.Before(e.st.last) {
		return nil
	}
	e.st.last, e.st.stepped = now, true

	k := Derive(Known(now, r, e.opt.StaleAfter))
	var ev []Event
	ev = append(ev, e.trackSignals(now, k)...)
	ev = append(ev, e.checkCountdown(now, k)...)

	level := e.st.level
	f, fired, top := e.evaluateRules(now, k, level)
	if fired && f.rule.Level.Rank() > level {
		return append(ev, e.escalate(now, k, f)...)
	}
	if fired && e.shortensCountdown(now, f.rule) {
		return append(ev, e.startCountdown(now, f.rule, refOf(f.index, f.rule)))
	}
	return append(ev, e.recover(now, k, top)...)
}

// trackSignals reports ladder metrics that became unknown, and lost ones
// that are known again. A loss counts only while the level is above ok or a
// rule was holding at the last Step.
func (e *Engine) trackSignals(now time.Time, k Readings) []Event {
	watching := e.st.level > 0 || e.st.anyHolding
	var lost, restored []string
	for _, m := range e.ladder {
		_, known := k[m]
		switch {
		case known && e.st.lost[m]:
			delete(e.st.lost, m)
			restored = append(restored, m)
		case !known && e.st.known[m] && watching:
			e.st.lost[m] = true
			lost = append(lost, m)
		}
		e.st.known[m] = known
	}
	var ev []Event
	if len(lost) > 0 {
		ev = append(ev, SignalLost{At: now, Metrics: lost})
	}
	if len(restored) > 0 {
		ev = append(ev, SignalRestored{At: now, Metrics: restored})
	}
	return ev
}

// escalate moves straight to the level of the fired rule f.
func (e *Engine) escalate(now time.Time, k Readings, f firing) []Event {
	from, to := e.st.level, f.rule.Level.Rank()
	e.st.level = to
	e.st.calm.reset()

	ref := refOf(f.index, f.rule)
	ev := []Event{LevelChanged{
		At: now, From: levelName(from), To: levelName(to), Direction: Escalate,
		Rule: &ref, Metric: f.rule.Metric, Value: k[f.rule.Metric].Value,
	}}
	if from < rankThrottle && to >= rankThrottle {
		ev = append(ev, e.recordTrip(now)...)
	}
	if to == rankPoweroff {
		ev = append(ev, e.startCountdown(now, f.rule, ref))
	}
	return ev
}

// recover tracks the calm dwell and steps down one level each time it has
// lasted a full window. Unknown readings are not calm, and neither is a Step
// where a rule for the current level or higher holds (top is the highest
// level of a holding rule): the level stays while its cause does. The
// poweroff level is left only through an abort, never by recovery.
func (e *Engine) recover(now time.Time, k Readings, top int) []Event {
	rec := e.settings.Recovery
	rd, known := k[rec.Metric]
	if e.st.level == rankPoweroff || !known || rd.Value >= rec.Below || top >= e.st.level {
		e.st.calm.reset()
		return nil
	}
	e.st.calm.hold(now)
	if e.st.level <= e.recoveryFloor() || !e.st.calm.lasted(now, rec.Window) {
		return nil
	}

	from := e.st.level
	e.st.level--
	e.st.calm.reset()
	e.st.calm.hold(now) // the next step takes a full window again
	ev := []Event{LevelChanged{
		At: now, From: levelName(from), To: levelName(e.st.level), Direction: Recover,
		Metric: rec.Metric, Value: rd.Value,
	}}
	if e.st.level == 0 {
		ev = append(ev, Recovered{At: now})
	}
	return ev
}
