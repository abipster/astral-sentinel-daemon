package plugin

import "time"

// SampleSink is an optional interface of an Output. The daemon calls Observe
// once per tick with the latest readings and status. Observe must not block
// or do I/O: store the snapshot and return.
//
// The caller gives Observe fresh maps and slices that it does not reuse, so
// a sink may keep the Snapshot without copying it.
type SampleSink interface {
	Observe(s Snapshot)
}

// Snapshot is the state of the daemon after one tick. It holds plain strings
// and numbers, so this package imports no core package.
type Snapshot struct {
	// At is when the snapshot was taken.
	At time.Time
	// Level is the level number: 0 is ok, 1 to 5 are the levels above it.
	Level int
	// LevelName is the name of Level.
	LevelName string
	// Mode is the host mode: "host", "vm" or "switching".
	Mode string
	// Values holds the readings given to the engine by dotted metric name,
	// including derived ones such as gpu.pin_spread. A failed or hidden
	// metric is absent, never zero.
	Values map[string]float64
	// Sources holds the availability and error counts of each source.
	Sources []SourceState
	// Loop holds the sampling loop's counters.
	Loop LoopStats
	// Plugins holds the error counters of each plugin.
	Plugins []PluginCounters
}

// SourceState is the state of one source.
type SourceState struct {
	// Name is the source's registered name.
	Name string
	// State is "available", "unavailable" or "switching".
	State string
	// Reason says why the source is not available, or is "".
	Reason string
	// Degraded is true when the source has been missing longer than expected.
	Degraded bool
	// Errors and Timeouts count failed and timed-out reads.
	Errors, Timeouts uint64
}

// LoopStats holds the counters of the sampling loop.
type LoopStats struct {
	// Ticks counts completed ticks.
	Ticks uint64
	// Overruns counts ticks that took longer than the interval.
	Overruns uint64
	// DroppedEvents counts events the loop could not hand to the host.
	DroppedEvents uint64
	// Last, Max and Sum are the latency of the last tick, the longest tick
	// and the sum over all ticks.
	Last, Max, Sum time.Duration
}

// PluginCounters holds the error counters of one plugin.
type PluginCounters struct { //nolint:revive // the name is the one the ticket specifies
	// Kind is "source", "output" or "action"; Type is the registered name.
	Kind, Type string
	// Errors, Panics, Timeouts and Dropped count failed calls, panics,
	// timeouts and events the plugin never got.
	Errors, Panics, Timeouts, Dropped uint64
}
