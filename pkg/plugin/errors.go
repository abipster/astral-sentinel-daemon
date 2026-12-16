package plugin

import "errors"

// The errors a Source returns from Read. A source wraps them with %w and
// names itself, never a host value (a path, an address or a serial).
// Callers match them with errors.Is.
var (
	// ErrDeviceGone means the device the source reads is not present.
	ErrDeviceGone = errors.New("source device not present")
	// ErrReadFailed means the device is present but a read failed.
	ErrReadFailed = errors.New("source read failed")
	// ErrReadTimeout means the read did not finish within its budget.
	ErrReadTimeout = errors.New("source read timed out")
	// ErrNotSupported means the device does not offer the metric.
	ErrNotSupported = errors.New("metric not supported")
)
