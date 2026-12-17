// Package availability turns each loop's source read results and the current
// time into per-source states, the host/VM/switching mode, the samples that
// may reach the policy engine, and the events and status for the alert, the
// status API and the metrics gauge.
//
// The package is pure: it never reads a source, never looks at a clock and
// starts no goroutine or timer. The caller passes the time and the results to
// Tracker.Step. A missing or switching source is never a value: its metrics
// are left out of the output, and no state here can lead to a power off
// (Rule 2). Output has no level, action or power field on purpose.
package availability
