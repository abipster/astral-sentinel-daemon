package plugin

import (
	"context"
	"time"
)

// EventKind says what an Event reports.
type EventKind string

// The kinds of Event an output receives.
const (
	// EventLevelChange reports that the daemon changed level.
	EventLevelChange EventKind = "level_change"
	// EventActionResult reports the result of an action.
	EventActionResult EventKind = "action_result"
	// EventSourceState reports that a source became available or lost.
	EventSourceState EventKind = "source_state"
	// EventSample carries the latest metrics.
	EventSample EventKind = "sample"
)

// Event is what an output receives.
type Event struct {
	// At is when the event happened.
	At time.Time
	// Kind says what the event reports.
	Kind EventKind
	// Level is the level number: 0 is ok, 1 to 5 are the levels above it.
	Level int
	// LevelName is the name of Level.
	LevelName string
	// Message is a short text. It never holds a secret.
	Message string
	// Values holds the metrics at the time, by dotted name.
	Values map[string]float64
	// Fields holds kind-specific detail, such as an action or source name.
	Fields map[string]string
}

// Output receives events: an observability or alarm plugin.
type Output interface {
	// Name is the registered name of the output.
	Name() string
	// Handle delivers one event. It may be slow: the host bounds each call
	// with a timeout and cancels ctx when it expires.
	Handle(ctx context.Context, ev Event) error
	// Close releases what the output holds.
	Close() error
}
