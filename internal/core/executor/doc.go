// Package executor turns the policy engine's events into action calls.
//
// On escalation it applies the actions bound to every level it climbs, in
// config order; on recovery it reverts them in reverse order with the values
// they saved (Rule 5). It also owns the power-off countdown: the timer, the
// user's cancel, the abort on recovery or signal loss, the final sensor
// check on live data and the dry-run gate (Rule 4).
//
// Two goroutines keep the parts apart. The ladder worker makes the level
// calls one at a time. The countdown controller runs each countdown in its
// own goroutine, so a hung ladder action can never delay a cancel, an abort
// or the final check. Submit and Cancel never wait for either (Rule 1).
//
// The executor powers off only when a power-off rule holds on known live
// readings: an absent, stale or non-finite reading is unknown, never 0, and
// an unknown reading aborts the countdown (Rule 2).
//
// The package does no I/O and has no OS-specific code (Rule 8): actions,
// live readings, events and time all come in through Deps.
package executor
