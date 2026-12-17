package availability

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// Tracker keeps the availability state of the configured sources. It is not
// safe for concurrent use: the loop owns it.
type Tracker struct {
	grace      time.Duration
	modeSource string
	gpu        map[string]bool
	names      []string // sorted
	src        map[string]*source

	started   bool
	last      time.Time
	mode      Mode
	modeSince time.Time
	modeStuck bool // ModeStuck already emitted for this switching episode
	modeKnown bool // ModeSource is a configured source
	modeRead  bool // the first mode reading was taken
}

type source struct {
	state        State
	reason       Reason
	since        time.Time
	missingSince time.Time // zero when the source is available
	degraded     bool
}

// New returns a Tracker for the configured sources. Zero fields of opt take
// their defaults. It returns ErrBadOptions for an empty or duplicate source
// name or a negative Grace.
func New(sources []string, opt Options) (*Tracker, error) {
	if opt.Grace == 0 {
		opt.Grace = DefaultGrace
	}
	if opt.ModeSource == "" {
		opt.ModeSource = DefaultModeSource
	}
	if len(opt.GPUSources) == 0 {
		opt.GPUSources = DefaultGPUSources()
	}
	if opt.Grace < 0 {
		return nil, fmt.Errorf("%w: grace must be positive", ErrBadOptions)
	}
	t := &Tracker{
		grace:      opt.Grace,
		modeSource: opt.ModeSource,
		gpu:        make(map[string]bool, len(opt.GPUSources)),
		src:        make(map[string]*source, len(sources)),
		mode:       ModeHost,
	}
	for _, name := range sources {
		if name == "" {
			return nil, fmt.Errorf("%w: empty source name", ErrBadOptions)
		}
		if _, dup := t.src[name]; dup {
			return nil, fmt.Errorf("%w: duplicate source name %q", ErrBadOptions, name)
		}
		t.src[name] = &source{state: StateAvailable}
		t.names = append(t.names, name)
	}
	sort.Strings(t.names)
	for _, name := range opt.GPUSources {
		t.gpu[name] = true
	}
	_, t.modeKnown = t.src[opt.ModeSource]
	return t, nil
}

// Step folds one loop's results taken at now into the state and returns the
// samples of the available sources, the events of this Step and the status.
// A now earlier than the previous Step is ignored. A result for an
// unconfigured source is ignored, and a configured source with no result is
// unavailable. If a source has several results, the last one counts.
func (t *Tracker) Step(now time.Time, results []Result) Output {
	if t.started && now.Before(t.last) {
		return Output{Status: t.Status()}
	}
	first := !t.started
	if first {
		t.started = true
		t.modeSince = now
	}
	t.last = now

	byName := make(map[string]Result, len(results))
	for _, r := range results {
		if _, ok := t.src[r.Source]; ok {
			byName[r.Source] = r
		}
	}

	var events []Event
	if changed, from := t.updateMode(now, byName); changed {
		events = append(events, ModeChanged{At: now, From: from, To: t.mode})
	}
	modeChanged := len(events) > 0 // ModeChanged is the first event

	var samples []plugin.Sample
	for _, name := range t.names {
		s := t.src[name]
		res, ok := byName[name]
		state, reason := t.classify(name, res, ok)
		if first {
			s.state, s.reason, s.since = state, reason, now
		} else if state != s.state {
			events = append(events, SourceStateChanged{At: now, Source: name, From: s.state, To: state, Reason: reason})
			s.state, s.since = state, now
		}
		s.reason = reason
		if state == StateAvailable {
			samples = append(samples, res.Sample)
		}
		events = append(events, t.updateGrace(now, name, s, modeChanged && t.gpu[name])...)
	}
	events = append(events, t.checkStuck(now)...)
	return Output{Samples: samples, Events: events, Status: t.Status()}
}

// Status returns a copy of the current state.
func (t *Tracker) Status() Status {
	st := Status{Mode: t.mode, ModeSince: t.modeSince, Sources: make([]SourceStatus, 0, len(t.names))}
	for _, name := range t.names {
		s := t.src[name]
		st.Sources = append(st.Sources, SourceStatus{
			Name:     name,
			State:    s.state,
			Reason:   s.reason,
			Since:    s.since,
			Expected: t.expected(name),
			Degraded: s.degraded,
		})
	}
	return st
}

// updateMode reads the mode from the mode source. It reports whether the mode
// changed and what it was. An unreadable mode source holds the mode. The
// first reading sets the mode without a change.
func (t *Tracker) updateMode(now time.Time, byName map[string]Result) (changed bool, from Mode) {
	from = t.mode
	if !t.modeKnown {
		return false, from
	}
	res, ok := byName[t.modeSource]
	if !ok || res.Err != nil {
		return false, from
	}
	nvidia, okN := res.Sample.Values[plugin.MetricGPUDriverNVIDIA]
	vfio, okV := res.Sample.Values[plugin.MetricGPUDriverVFIOPCI]
	if !okN || !okV {
		return false, from
	}
	var mode Mode
	switch {
	case nvidia == 1 && vfio == 0:
		mode = ModeHost
	case nvidia == 0 && vfio == 1:
		mode = ModeVM
	default:
		mode = ModeSwitching
	}
	if !t.modeRead {
		t.modeRead = true
		t.mode, t.modeSince = mode, now
		return false, from
	}
	if mode == t.mode {
		return false, from
	}
	t.mode, t.modeSince, t.modeStuck = mode, now, false
	return true, from
}

// classify gives the state and reason of a source for this Step.
func (t *Tracker) classify(name string, res Result, ok bool) (State, Reason) {
	if t.mode == ModeSwitching && t.gpu[name] {
		return StateSwitching, ReasonNone
	}
	switch {
	case !ok:
		return StateUnavailable, ReasonNoResult
	case res.Err == nil:
		return StateAvailable, ReasonNone
	case errors.Is(res.Err, plugin.ErrDeviceGone):
		return StateUnavailable, ReasonDeviceGone
	case errors.Is(res.Err, plugin.ErrReadTimeout):
		return StateUnavailable, ReasonTimeout
	case errors.Is(res.Err, plugin.ErrNotSupported):
		return StateUnavailable, ReasonNotSupported
	default:
		return StateUnavailable, ReasonReadFailed
	}
}

// expected reports whether a source is expected to be readable in the
// current mode.
func (t *Tracker) expected(name string) bool {
	switch t.mode {
	case ModeVM:
		return !t.gpu[name]
	case ModeSwitching:
		return false
	default:
		return true
	}
}

// updateGrace runs the missing clock of one source and emits its degraded and
// restored events. The clock starts at the first missing Step. It restarts at
// a mode change only when restart is set, for the GPU sources, whose
// expectation depends on the mode.
func (t *Tracker) updateGrace(now time.Time, name string, s *source, restart bool) []Event {
	if s.state == StateAvailable {
		s.missingSince = time.Time{}
	} else if s.missingSince.IsZero() || restart {
		s.missingSince = now
	}
	expectedMissing := s.state != StateAvailable && t.expected(name)
	switch {
	case s.degraded && !expectedMissing:
		s.degraded = false
		return []Event{SourceRestored{At: now, Source: name}}
	case !s.degraded && expectedMissing && now.Sub(s.missingSince) >= t.grace:
		s.degraded = true
		return []Event{SourceDegraded{At: now, Source: name, Mode: t.mode, Reason: s.reason, Since: s.missingSince}}
	}
	return nil
}

// checkStuck emits ModeStuck once when the mode has been switching for the
// grace.
func (t *Tracker) checkStuck(now time.Time) []Event {
	if t.mode != ModeSwitching || t.modeStuck || now.Sub(t.modeSince) < t.grace {
		return nil
	}
	t.modeStuck = true
	return []Event{ModeStuck{At: now, Since: t.modeSince}}
}
