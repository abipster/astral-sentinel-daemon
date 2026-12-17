package executor

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// The errors of the executor.
var (
	// ErrBadOptions is returned by New for a nil dependency or a duration
	// that is not greater than 0.
	ErrBadOptions = errors.New("executor: bad options")
	// ErrNoCountdown is returned by Cancel when no countdown is running.
	ErrNoCountdown = errors.New("executor: no power-off countdown is running")
	// ErrTooLate is returned by Cancel once the power-off has started.
	ErrTooLate = errors.New("executor: the power-off has already started")
	// ErrStopped is returned by Start after Shutdown.
	ErrStopped = errors.New("executor: shut down")
)

// Action is what the executor needs from host.ActionHandle (AST-12). The
// host bounds each call with a timeout and recovers panics, returning
// host.ErrTimeout or host.ErrPanic.
type Action interface {
	Name() string
	Apply(ctx context.Context, req plugin.Request) (plugin.Result, error)
	// Revert restores saved, from Result.Saved. Revert(ctx, nil) means
	// "restore your documented default; do nothing if nothing is applied".
	Revert(ctx context.Context, saved plugin.State) error
}

// LateAction is the optional part of an Action that host.ActionHandle
// implements. After an Apply times out the action may still be running and
// may still change the host; its Saved values then arrive late. The executor
// reverts such an action only once Busy is false, with the values of
// LateSaved, and never with nil (Rule 5). An Action without these methods is
// reverted with nil.
type LateAction interface {
	// Busy reports whether a call is still running. Apply and Revert return
	// host.ErrBusy meanwhile.
	Busy() bool
	// LateSaved returns the Saved values of timed-out Apply calls, oldest
	// first, and forgets them.
	LateSaved() []plugin.State
}

// ActionSource returns the actions bound to a level, in config order.
type ActionSource func(l config.LevelName) []Action

// LiveReader re-reads the sources now, not the last tick, and returns only
// the metrics of available sources, with their read time. An absent metric
// is unknown, never 0 (Rule 2). The run loop (AST-45) implements it, bounded
// by ctx.
type LiveReader interface {
	ReadLive(ctx context.Context) (policy.Readings, error)
}

// Emitter receives the action-result events: host.Host or the dispatcher.
// Emit must not block and must not call back into the Executor.
type Emitter interface {
	Emit(ev plugin.Event)
}

// Clock tells the time and makes timers. Tests inject a fake one.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
}

// Timer is a one-shot timer made by a Clock.
type Timer interface {
	// C delivers the time once, when the timer fires.
	C() <-chan time.Time
	// Stop stops the timer. It returns false if the timer had already
	// fired or been stopped.
	Stop() bool
}

// Deps are what the executor works with. All but Clock and Logger are
// required.
type Deps struct {
	// Actions returns the actions of each level.
	Actions ActionSource
	// Live is read by the final check.
	Live LiveReader
	// Emit receives every action result.
	Emit Emitter
	// CancelEngine runs Engine.Cancel serialised with Step and fans out its
	// events. Cancel calls it once the countdown has stopped.
	CancelEngine func(now time.Time) error
	// EndCountdown runs Engine.CountdownEnded serialised with Step and fans
	// out its events. The executor calls it when it ends a countdown on its
	// own: the final check failed (reason signal_lost or recovered) or every
	// power-off action failed (ReasonPoweroffFailed).
	EndCountdown func(now time.Time, reason string) error
	// Clock is the time source. Nil means the real clock.
	Clock Clock
	// Logger receives the executor's log lines. Nil means slog.Default().
	Logger *slog.Logger
}

// Defaults for Options. They are Go options, not config keys.
const (
	DefaultFinalCheckTimeout = 2 * time.Second
	DefaultFinalCheckMaxAge  = time.Second
)

// Options tune the executor. Start from DefaultOptions.
type Options struct {
	// DryRun gives every action Request.DryRun true and reverts nothing
	// (Rule 4).
	DryRun bool
	// FinalCheckTimeout bounds the live read of the final check.
	FinalCheckTimeout time.Duration
	// FinalCheckMaxAge is the age past which a live reading is unknown.
	FinalCheckMaxAge time.Duration
	// RevertOnShutdown reverts every applied action on Shutdown.
	RevertOnShutdown bool
	// StartupSweep calls Revert(ctx, nil) on every configured action when
	// the executor starts, to undo what a previous run may have left.
	StartupSweep bool
}

// DefaultOptions returns the default Options.
func DefaultOptions() Options {
	return Options{
		FinalCheckTimeout: DefaultFinalCheckTimeout,
		FinalCheckMaxAge:  DefaultFinalCheckMaxAge,
		RevertOnShutdown:  true,
		StartupSweep:      true,
	}
}

// Phase is the step an action result belongs to: the "phase" field.
type Phase string

// The phases.
const (
	PhaseApply              Phase = "apply"
	PhaseRevert             Phase = "revert"
	PhaseCountdownStarted   Phase = "countdown_started"
	PhaseFinalCheck         Phase = "final_check"
	PhasePoweroff           Phase = "poweroff"
	PhaseCountdownAborted   Phase = "countdown_aborted"
	PhaseCountdownCancelled Phase = "countdown_cancelled"
	PhaseStartupSweep       Phase = "startup_sweep"
	PhaseShutdownRevert     Phase = "shutdown_revert"
)

// Outcome is how a call went: the "status" field.
type Outcome string

// The outcomes.
const (
	OutcomeOK      Outcome = "ok"
	OutcomeError   Outcome = "error"
	OutcomeTimeout Outcome = "timeout"
	OutcomePanic   Outcome = "panic"
	OutcomeSkipped Outcome = "skipped"
)

// The keys of plugin.Event.Fields in an action result.
const (
	FieldAction = "action"
	FieldPhase  = "phase"
	FieldStatus = "status"
	FieldDryRun = "dry_run"
	FieldError  = "error"
	// FieldReason is set on countdown_aborted.
	FieldReason = "reason"
)

// The countdown reasons the executor adds to policy's.
const (
	// ReasonPoweroffFailed: every power-off action failed.
	ReasonPoweroffFailed = "poweroff_failed"
	// ReasonLevelChanged: a LevelChanged below poweroff arrived.
	ReasonLevelChanged = "level_changed"
	// ReasonShutdown: the executor shut down.
	ReasonShutdown = "shutdown"
	// ReasonInternalError: the countdown controller panicked.
	ReasonInternalError = "internal_error"
)

// CountdownState is where the power-off countdown is.
type CountdownState string

// The countdown states.
const (
	// CountdownIdle: no countdown.
	CountdownIdle CountdownState = "idle"
	// CountdownCounting: the timer runs.
	CountdownCounting CountdownState = "counting"
	// CountdownChecking: the timer fired, the final check reads live data.
	CountdownChecking CountdownState = "checking"
	// CountdownFiring: the check passed, the power-off actions run.
	CountdownFiring CountdownState = "firing"
	// CountdownDone: the power-off actions ran. A new countdown can start
	// only if none of them powered off for real.
	CountdownDone CountdownState = "done"
)

// Status is a read-only copy of the executor's state.
type Status struct {
	// DesiredLevel is the level of the last LevelChanged.
	DesiredLevel config.LevelName
	// AppliedLevel is the highest level whose actions were all called.
	AppliedLevel config.LevelName
	// Applied lists the actions to revert, in the order they were applied.
	Applied   []AppliedAction
	Countdown CountdownStatus
	// PoweroffIssued is set once a power-off action succeeded for real.
	PoweroffIssued bool
	DryRun         bool
	Counters       Counters
}

// AppliedAction is one action the executor will revert.
type AppliedAction struct {
	Level  config.LevelName
	Action string
	// Uncertain is set after a timeout or a panic: the action may or may
	// not have acted. It is reverted with its late Saved values once they
	// arrive (LateAction), else with Revert(ctx, nil).
	Uncertain bool
}

// CountdownStatus describes the power-off countdown.
type CountdownStatus struct {
	State CountdownState
	// Deadline is when the timer fires: PoweroffStart.At + Countdown.
	Deadline time.Time
	HardTrip bool
	Armed    bool
}

// Counters count what the executor did since it was built.
type Counters struct {
	Applies             uint64
	Reverts             uint64
	Failures            uint64
	CountdownsStarted   uint64
	CountdownsAborted   uint64
	CountdownsCancelled uint64
}
