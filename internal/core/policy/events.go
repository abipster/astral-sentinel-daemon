package policy

import (
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
)

// Event is something the engine decided. Events carry values, not text.
type Event interface {
	// Time is when the event happened: the now of the call that emitted it.
	Time() time.Time
	event()
}

// Direction says which way a level change went.
type Direction string

// The level change directions.
const (
	Escalate Direction = "escalate"
	Recover  Direction = "recover"
)

// The reasons of a PoweroffAbort. CountdownEnded passes its own reason
// through, so other values are possible.
const (
	// ReasonRecovered: no power-off rule holds any more.
	ReasonRecovered = "recovered"
	// ReasonSignalLost: a reading the power-off rules need is unknown.
	ReasonSignalLost = "signal_lost"
	// ReasonCancelled: the user cancelled the countdown.
	ReasonCancelled = "cancelled"
)

// LevelChanged reports a new level. On escalation, the executor applies the
// actions of every level in (From, To] in order; on recovery it reverts them.
type LevelChanged struct {
	At        time.Time
	From, To  config.LevelName
	Direction Direction
	// Rule is the rule that fired, for an escalation. It is nil for a
	// recovery.
	Rule *RuleRef
	// Metric and Value are the reading behind the change: the rule's metric
	// on escalation, the recovery metric on a recovery step. Both are empty
	// when a power-off countdown is aborted.
	Metric string
	Value  float64
}

// Recovered reports the step from warn back to ok.
type Recovered struct{ At time.Time }

// Latched reports that repeated trips latched the level at throttle. The
// user should reseat or replace the cable, then clear the latch.
type Latched struct {
	At     time.Time
	Trips  int
	Window time.Duration
}

// LatchCleared reports that ClearLatch cleared the latch.
type LatchCleared struct{ At time.Time }

// PoweroffStart tells the executor to start a power-off countdown. While a
// normal countdown runs, a hard-trip rule that fires and would end sooner
// emits a second PoweroffStart (HardTrip true, the hard-trip countdown from
// At), with no PoweroffAbort before it: the executor must then shorten the
// running countdown to At + Countdown.
type PoweroffStart struct {
	At        time.Time
	Countdown time.Duration
	HardTrip  bool
	// Armed is settings.poweroff.armed, passed through for the dry-run.
	Armed bool
	Rule  RuleRef
}

// PoweroffAbort tells the executor to stop the countdown. The level is back
// at pause.
type PoweroffAbort struct {
	At     time.Time
	Reason string
}

// SignalLost reports ladder metrics that became unknown while the level was
// above ok or a rule was holding. It is emitted once per loss.
type SignalLost struct {
	At      time.Time
	Metrics []string
}

// SignalRestored reports lost metrics that are known again.
type SignalRestored struct {
	At      time.Time
	Metrics []string
}

// Time implements Event.
func (e LevelChanged) Time() time.Time { return e.At }

// Time implements Event.
func (e Recovered) Time() time.Time { return e.At }

// Time implements Event.
func (e Latched) Time() time.Time { return e.At }

// Time implements Event.
func (e LatchCleared) Time() time.Time { return e.At }

// Time implements Event.
func (e PoweroffStart) Time() time.Time { return e.At }

// Time implements Event.
func (e PoweroffAbort) Time() time.Time { return e.At }

// Time implements Event.
func (e SignalLost) Time() time.Time { return e.At }

// Time implements Event.
func (e SignalRestored) Time() time.Time { return e.At }

func (LevelChanged) event()   {}
func (Recovered) event()      {}
func (Latched) event()        {}
func (LatchCleared) event()   {}
func (PoweroffStart) event()  {}
func (PoweroffAbort) event()  {}
func (SignalLost) event()     {}
func (SignalRestored) event() {}
