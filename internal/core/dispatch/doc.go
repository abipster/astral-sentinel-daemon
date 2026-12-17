// Package dispatch maps the events of the policy engine and of source
// availability onto plugin.Event, applies the shared anti-spam policy (dedup,
// cooldown, per-output min_level) and fans them out to every output.
//
// Dispatch returns once every output queue has accepted or dropped the event.
// It never waits for delivery, so the loop (Rule 1) and the executor (Rule 3)
// are never blocked by an output. The package does no I/O, starts no
// goroutine and reads no clock: the caller passes the time.
package dispatch
