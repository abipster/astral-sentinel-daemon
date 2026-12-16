// Package plugin is the public contract between the daemon core and its
// plugins. It has no OS-specific imports, so the core builds on every
// platform; the platform code lives in the plugins.
package plugin

import (
	"context"
	"time"
)

// Source reads raw metrics from one piece of hardware or the OS. A source is
// read-only: it never changes the thing it reads.
type Source interface {
	// Name is the registered name of the source, for example "hwmon".
	Name() string
	// Read returns the current values. It is bounded: it returns before the
	// source's read budget runs out, with ErrReadTimeout if it must. A
	// failed read is an error, never a value such as 0.
	Read(ctx context.Context) (Sample, error)
	// Close releases what the source holds. It is safe to call once.
	Close() error
}

// Sample is one reading of a source.
type Sample struct {
	// At is when the source read the values.
	At time.Time
	// Values maps a dotted metric name (see metrics.go) to its value in SI
	// units. Only raw readings are here; derived values belong to the core.
	Values map[string]float64
}
