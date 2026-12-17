package availability

import "time"

// Event is a change reported by Step. The concrete types are ModeChanged,
// SourceStateChanged, SourceDegraded, SourceRestored and ModeStuck. Events
// carry values, not text: the alert layer words them.
type Event interface {
	// When is the time of the Step that produced the event.
	When() time.Time
	isEvent()
}

// ModeChanged says the mode changed.
type ModeChanged struct {
	At       time.Time
	From, To Mode
}

// SourceStateChanged says the state of a source changed. Reason is the
// reason of the new state.
type SourceStateChanged struct {
	At       time.Time
	Source   string
	From, To State
	Reason   Reason
}

// SourceDegraded says an expected source has been missing for the grace. It
// is emitted once per episode. Since is when the source went missing (or when
// the mode last changed, if later).
type SourceDegraded struct {
	At     time.Time
	Source string
	Mode   Mode
	Reason Reason
	Since  time.Time
}

// SourceRestored ends the episode of a SourceDegraded: the source read again
// or it is no longer expected.
type SourceRestored struct {
	At     time.Time
	Source string
}

// ModeStuck says the mode has been switching for the grace. It is emitted
// once per episode. Since is when the mode became switching.
type ModeStuck struct {
	At    time.Time
	Since time.Time
}

// When returns the time of the Step that produced the event.
func (e ModeChanged) When() time.Time { return e.At }

// When returns the time of the Step that produced the event.
func (e SourceStateChanged) When() time.Time { return e.At }

// When returns the time of the Step that produced the event.
func (e SourceDegraded) When() time.Time { return e.At }

// When returns the time of the Step that produced the event.
func (e SourceRestored) When() time.Time { return e.At }

// When returns the time of the Step that produced the event.
func (e ModeStuck) When() time.Time { return e.At }

func (ModeChanged) isEvent()        {}
func (SourceStateChanged) isEvent() {}
func (SourceDegraded) isEvent()     {}
func (SourceRestored) isEvent()     {}
func (ModeStuck) isEvent()          {}
