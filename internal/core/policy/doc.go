// Package policy is the policy engine: it turns readings and the current
// time into level decisions and events, using the rules and settings of a
// validated config.
//
// It is the most safety-critical logic in the daemon, so it is pure: it does
// no I/O, never reads the clock, starts no goroutines or timers, and never
// treats a missing reading as a value. Time moves only when the caller calls
// Engine.Step, Engine.Cancel, Engine.ClearLatch or Engine.CountdownEnded.
//
// The engine decides; it does not act. Events tell the action executor
// (AST-14) and the dispatcher (AST-13) what changed. The power-off countdown
// itself, its final sensor check and the dry-run belong to the executor: the
// engine only emits PoweroffStart and PoweroffAbort.
//
// An Engine is not safe for concurrent use: the caller serialises its calls.
package policy
