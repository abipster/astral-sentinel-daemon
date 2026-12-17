// Package loop is the daemon's sampling loop. Every Options.Interval it reads
// every source concurrently, bounded by Options.ReadDeadline, folds the
// results through source availability, steps the policy engine and hands the
// events to the dispatcher (the outputs) and then to the executor (the
// actions). It also sends the systemd notifications: READY=1 after the first
// tick, WATCHDOG=1 while ticks keep completing, STOPPING=1 on shutdown.
//
// Rule 1: nothing the loop calls can stall a tick. Each source has its own
// worker goroutine, and a worker still busy with an earlier read is not asked
// again. The dispatcher, the executor and the observer each sit behind a
// bounded queue with its own goroutine and panic recovery; a full queue drops
// and counts.
//
// Rule 2: a failed, timed-out or late read is never a value. Its metrics are
// absent from the readings given to the engine.
//
// Rule 3: an event goes to the dispatcher before the executor, and the
// executor's goroutine waits (at most Options.NotifyWait) until the
// dispatcher has handled it.
//
// The loop owns the engine: Step, Cancel and CountdownEnded are serialised
// under one lock. Policy time comes only from Options.Clock. Real time is
// used only to bound goroutine hand-offs (the read deadline and the notify
// wait), never as a policy time.
package loop
