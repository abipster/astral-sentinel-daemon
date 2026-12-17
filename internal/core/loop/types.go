package loop

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/availability"
	"github.com/abipster/astral-sentinel-daemon/internal/core/dispatch"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
)

// The errors of the loop.
var (
	// ErrBadOptions is returned by New for a missing dependency or a bad
	// duration.
	ErrBadOptions = errors.New("loop: bad options")
	// ErrStopped is returned by the engine and live-read calls once the loop
	// is shutting down or has not started.
	ErrStopped = errors.New("loop: stopped")
)

// Availability is the source availability tracker (*availability.Tracker).
type Availability interface {
	Step(now time.Time, results []availability.Result) availability.Output
}

// Engine is the policy engine (*policy.Engine). The loop serialises every
// call.
type Engine interface {
	Step(now time.Time, r policy.Readings) []policy.Event
	Cancel(now time.Time) []policy.Event
	CountdownEnded(now time.Time, reason string) []policy.Event
	State() policy.State
}

// Dispatcher notifies the outputs (*dispatch.Dispatcher).
type Dispatcher interface {
	Dispatch(now time.Time, evs ...any) dispatch.Receipt
}

// Executor runs the actions (*executor.Executor).
type Executor interface {
	Submit(ev policy.Event)
	// Shutdown aborts a countdown and reverts the applied actions.
	Shutdown(ctx context.Context) error
}

// Journal records policy events for the operator (*journal.Journal). Record
// must not block.
type Journal interface {
	Record(ev policy.Event)
}

// Observer receives the state after each tick, on its own goroutine. A slow
// observer misses observations; it never delays a tick.
type Observer interface {
	Observe(o Observation)
}

// ObserverFunc is a func that is an Observer.
type ObserverFunc func(o Observation)

// Observe calls f.
func (f ObserverFunc) Observe(o Observation) { f(o) }

// Observation is the state after one tick. Its maps and slices are fresh:
// the observer may keep them.
type Observation struct {
	// At is the tick's time.
	At time.Time
	// Readings are the readings given to the engine, with the derived pin
	// metrics added. A failed or hidden metric is absent, never 0.
	Readings policy.Readings
	// Engine is the engine's state after the step.
	Engine policy.State
	// Availability is the availability status after the step.
	Availability availability.Status
	// Stats are the loop's counters after the tick.
	Stats Stats
}

// The systemd notification states the loop sends (the sd_notify protocol).
const (
	NotifyReady    = "READY=1"
	NotifyWatchdog = "WATCHDOG=1"
	NotifyStopping = "STOPPING=1"
)

// Notifier sends one systemd notification state. The sd_notify socket code
// is platform code outside core (Rule 8): the command injects it, and tests
// inject a recorder.
type Notifier interface {
	Notify(state string) (sent bool, err error)
}

// Teardown is one shutdown step after the executor, such as stopping the
// control API or the plugin host. It must return when ctx is done.
type Teardown func(ctx context.Context) error

// Defaults of Options. They are Go defaults, not config keys.
const (
	DefaultQueueSize   = 256
	DefaultStopTimeout = 10 * time.Second
	DefaultNotifyWait  = 500 * time.Millisecond
)

// Options tune the loop. Interval is required; a zero field takes its
// default.
type Options struct {
	// Interval is settings.sample_interval.
	Interval time.Duration
	// ReadDeadline bounds the reads of one tick. Default Interval/2.
	ReadDeadline time.Duration
	// QueueSize is the size of each consumer queue, in batches of events.
	// Default DefaultQueueSize.
	QueueSize int
	// HealthWindow: the loop is healthy, and sends WATCHDOG=1, while a tick
	// finished at most this long ago. Default 3*Interval.
	HealthWindow time.Duration
	// StopTimeout bounds the whole shutdown. Default DefaultStopTimeout.
	StopTimeout time.Duration
	// NotifyWait bounds how long the executor waits for the dispatcher to
	// handle an event first (Rule 3). Default DefaultNotifyWait.
	NotifyWait time.Duration
	// WatchdogInterval is how often to send WATCHDOG=1, as systemd asks
	// for it. 0 or less turns it off.
	WatchdogInterval time.Duration
	// Clock is the time source. Nil means the real clock.
	Clock Clock
	// Notifier sends the systemd notifications. Nil sends none.
	Notifier Notifier
	// Journal, if set, records every engine event.
	Journal Journal
	// Observer, if set, receives the state after every tick.
	Observer Observer
	// Teardown runs on shutdown after the executor, in order.
	Teardown []Teardown
	// Logger receives the loop's log lines. Nil means slog.Default().
	Logger *slog.Logger
}

// Stats are the loop's counters since Run started.
type Stats struct {
	// Ticks counts completed ticks.
	Ticks uint64
	// Overruns counts ticks whose latency was longer than the interval.
	Overruns uint64
	// Last, Max and Sum are the latency of the last tick, the longest tick
	// and the sum over all ticks: clock time from the tick's start to the
	// end of the engine step.
	Last, Max, Sum time.Duration
	// DroppedEvents counts events a full consumer queue dropped.
	DroppedEvents uint64
	// DroppedObservations counts observations the observer never got
	// because it was busy.
	DroppedObservations uint64
	// Sources holds the read counters of each source, in source order.
	Sources []SourceStats
}

// SourceStats are the read counters of one source.
type SourceStats struct {
	Name string
	// Errors counts failed reads, timeouts excluded.
	Errors uint64
	// Timeouts counts reads that did not answer within the read deadline,
	// and reads skipped because the previous one had not returned.
	Timeouts uint64
}
