package executor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// maxErrorLen is how much of an error's text an event carries.
const maxErrorLen = 200

// Ranks of the levels the executor treats specially.
var (
	rankPause    = config.LevelPause.Rank()
	rankPoweroff = config.LevelPoweroff.Rank()
)

// Executor applies and reverts the actions of each level and runs the
// power-off countdown. Build it with New.
type Executor struct {
	poweroffRules []config.Rule
	d             Deps
	opt           Options
	log           *slog.Logger
	clock         Clock

	wake       chan struct{} // 1 slot: a new desired level is waiting
	stop       chan struct{} // closed by Shutdown
	ladderDone chan struct{} // closed when the ladder worker exits

	mu       sync.Mutex
	started  bool
	closed   bool
	desired  int    // rank of the last LevelChanged.To
	reason   string // why desired was set, for Request.Reason
	applied  int    // rank of the highest level fully applied
	stack    []appliedEntry
	pending  []appliedEntry // reverts that found their action busy
	cd       *countdown     // nil when idle
	issued   bool           // a power-off action succeeded for real
	counters Counters

	shutdownOnce sync.Once
	shutdownErr  error
}

// New builds an executor for cfg. It runs config.Validate and returns
// ErrBadOptions for a nil dependency or a non-positive duration. Nothing is
// started.
func New(cfg *config.Config, d Deps, opt Options) (*Executor, error) {
	if err := config.Validate(cfg); err != nil {
		return nil, fmt.Errorf("executor: %w", err)
	}
	if err := checkDeps(d); err != nil {
		return nil, err
	}
	if opt.FinalCheckTimeout <= 0 || opt.FinalCheckMaxAge <= 0 {
		return nil, fmt.Errorf("%w: FinalCheckTimeout and FinalCheckMaxAge must be greater than 0", ErrBadOptions)
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	e := &Executor{
		d:          d,
		opt:        opt,
		log:        d.Logger,
		clock:      d.Clock,
		wake:       make(chan struct{}, 1),
		stop:       make(chan struct{}),
		ladderDone: make(chan struct{}),
	}
	for _, r := range cfg.Rules {
		if r.Level == config.LevelPoweroff {
			e.poweroffRules = append(e.poweroffRules, r)
		}
	}
	return e, nil
}

func checkDeps(d Deps) error {
	missing := ""
	switch {
	case d.Actions == nil:
		missing = "Actions"
	case d.Live == nil:
		missing = "Live"
	case d.Emit == nil:
		missing = "Emit"
	case d.CancelEngine == nil:
		missing = "CancelEngine"
	case d.EndCountdown == nil:
		missing = "EndCountdown"
	}
	if missing != "" {
		return fmt.Errorf("%w: Deps.%s is nil", ErrBadOptions, missing)
	}
	return nil
}

// Start starts the ladder worker and returns at once. The worker first runs
// the startup sweep, if enabled; events submitted meanwhile are handled
// after it. A second Start does nothing; Start after Shutdown returns
// ErrStopped.
func (e *Executor) Start(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrStopped
	}
	if e.started {
		return nil
	}
	e.started = true
	go e.runLadder(ctx)
	return nil
}

// Submit hands the executor an engine event. It never blocks and is safe for
// concurrent use. It uses LevelChanged, PoweroffStart and PoweroffAbort and
// ignores the other events.
func (e *Executor) Submit(ev policy.Event) {
	switch ev := ev.(type) {
	case policy.LevelChanged:
		e.submitLevel(ev)
	case policy.PoweroffStart:
		e.startCountdown(ev)
	case policy.PoweroffAbort:
		e.abortCountdown(ev.Reason)
	}
}

// submitLevel records the desired level and wakes the ladder worker. Only
// the latest level is kept: the worker reconciles to it.
func (e *Executor) submitLevel(ev policy.LevelChanged) {
	rank := ev.To.Rank()
	if rank == 0 && ev.To != policy.LevelOK {
		e.log.Warn("executor: ignoring a level change to an unknown level", "level", string(ev.To))
		return
	}
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.desired = rank
	e.reason = reasonOf(ev)
	e.mu.Unlock()

	select {
	case e.wake <- struct{}{}:
	default: // the worker is already due to wake
	}
	if rank < rankPoweroff {
		e.abortCountdown(ReasonLevelChanged)
	}
}

// reasonOf words a level change for Request.Reason.
func reasonOf(ev policy.LevelChanged) string {
	s := fmt.Sprintf("%s from %s to %s", ev.Direction, ev.From, ev.To)
	if ev.Rule != nil {
		s += fmt.Sprintf(", rule %d (%s above %g)", ev.Rule.Index, ev.Rule.Metric, ev.Rule.Above)
	}
	if ev.Metric != "" {
		s += fmt.Sprintf(", %s = %g", ev.Metric, ev.Value)
	}
	return s
}

// Status returns a copy of the executor's state.
func (e *Executor) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := Status{
		DesiredLevel:   levelName(e.desired),
		AppliedLevel:   levelName(e.applied),
		Countdown:      CountdownStatus{State: CountdownIdle},
		PoweroffIssued: e.issued,
		DryRun:         e.opt.DryRun,
		Counters:       e.counters,
	}
	for _, a := range slices.Concat(e.stack, e.pending) {
		s.Applied = append(s.Applied, AppliedAction{
			Level: levelName(a.rank), Action: a.action.Name(), Uncertain: a.uncertain,
		})
	}
	if cd := e.cd; cd != nil {
		s.Countdown = CountdownStatus{
			State: cd.state, Deadline: cd.deadline, HardTrip: cd.ev.HardTrip, Armed: cd.ev.Armed,
		}
	}
	return s
}

// Shutdown stops accepting events, aborts a countdown that has not fired,
// waits for the in-flight action call and then, with RevertOnShutdown,
// reverts every applied action, highest level first. Nothing is reverted
// after a real power-off. It is bounded by ctx and returns the joined
// errors; later calls return the first result.
func (e *Executor) Shutdown(ctx context.Context) error {
	e.shutdownOnce.Do(func() { e.shutdownErr = e.shutdown(ctx) })
	return e.shutdownErr
}

func (e *Executor) shutdown(ctx context.Context) error {
	e.mu.Lock()
	e.closed = true
	started := e.started
	cd := e.cd
	firing := cd != nil && cd.state == CountdownFiring
	if cd != nil && cd.running() {
		e.abortLocked(cd, ReasonShutdown)
	}
	e.mu.Unlock()

	close(e.stop)
	if started {
		select {
		case <-e.ladderDone:
		case <-ctx.Done():
			return fmt.Errorf("executor: an action call is still running: %w", ctx.Err())
		}
	}
	if firing {
		select {
		case <-cd.finished:
		case <-ctx.Done():
			return fmt.Errorf("executor: the power-off actions are still running: %w", ctx.Err())
		}
	}

	e.mu.Lock()
	issued := e.issued
	stack := slices.Concat(e.stack, e.pending)
	if !issued {
		e.stack, e.pending, e.applied = nil, nil, 0
	}
	e.mu.Unlock()
	switch {
	case issued:
		e.log.Info("executor: the host is powering off, nothing is reverted")
		return nil
	case e.opt.DryRun || !e.opt.RevertOnShutdown:
		return nil
	}
	return e.revertAll(ctx, stack)
}

// revertAll reverts the entries of stack, last applied first, each bounded
// by ctx. A failure does not stop the others.
func (e *Executor) revertAll(ctx context.Context, stack []appliedEntry) error {
	var errs []error
	for i := len(stack) - 1; i >= 0; i-- {
		ent := stack[i]
		rest := &ent
		for rest != nil {
			rest = e.revertEntry(ctx, *rest, boundedRevert, func(err error) {
				e.emit(report{
					phase: PhaseShutdownRevert, outcome: outcomeOf(err), action: ent.action.Name(),
					level: ent.rank, err: err,
				})
				if err != nil {
					errs = append(errs, fmt.Errorf("revert %s at %s: %w", ent.action.Name(), levelName(ent.rank), err))
				}
			})
			if rest != nil && !waitIdle(ctx, rest.action) {
				errs = append(errs, fmt.Errorf("revert %s at %s: %w", ent.action.Name(), levelName(ent.rank), host.ErrBusy))
				break
			}
		}
	}
	return errors.Join(errs...)
}

// boundedRevert calls Revert and gives up when ctx is done, even if the
// action ignores ctx.
func boundedRevert(ctx context.Context, a Action, saved plugin.State) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- callRevert(ctx, a, saved) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// callApply calls a.Apply and turns a panic into errPanicked.
func callApply(ctx context.Context, a Action, req plugin.Request) (res plugin.Result, err error) {
	defer func() {
		if recover() != nil {
			res, err = plugin.Result{}, errPanicked
		}
	}()
	return a.Apply(ctx, req)
}

// callRevert calls a.Revert and turns a panic into errPanicked.
func callRevert(ctx context.Context, a Action, saved plugin.State) (err error) {
	defer func() {
		if recover() != nil {
			err = errPanicked
		}
	}()
	return a.Revert(ctx, saved)
}

func (e *Executor) countApply(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err != nil {
		e.counters.Failures++
		return
	}
	e.counters.Applies++
}

func (e *Executor) countRevert(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err != nil {
		e.counters.Failures++
		return
	}
	e.counters.Reverts++
}

// isClosed reports whether Shutdown has begun.
func (e *Executor) isClosed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.closed
}

// levelName returns the name of a level rank, policy.LevelOK for 0.
func levelName(rank int) config.LevelName {
	if rank <= 0 || rank > len(config.LevelOrder) {
		return policy.LevelOK
	}
	return config.LevelOrder[rank-1]
}

// report is one action result to emit.
type report struct {
	phase   Phase
	outcome Outcome
	action  string
	level   int
	dryRun  bool
	message string // "" for the default "<phase> <action>: <outcome>"
	err     error
	reason  string // the countdown_aborted reason
}

// emit sends an EventActionResult and logs it. It never blocks: Emitter
// must not.
func (e *Executor) emit(r report) {
	f := map[string]string{
		FieldPhase:  string(r.phase),
		FieldStatus: string(r.outcome),
		FieldDryRun: strconv.FormatBool(r.dryRun),
	}
	if r.action != "" {
		f[FieldAction] = r.action
	}
	if r.err != nil {
		f[FieldError] = cut(r.err.Error(), maxErrorLen)
	}
	if r.reason != "" {
		f[FieldReason] = r.reason
	}
	msg := r.message
	if msg == "" {
		msg = fmt.Sprintf("%s %s: %s", r.phase, r.action, r.outcome)
	}
	if r.dryRun {
		msg += " (dry run)"
	}
	e.d.Emit.Emit(plugin.Event{
		At: e.clock.Now(), Kind: plugin.EventActionResult,
		Level: r.level, LevelName: string(levelName(r.level)),
		Message: msg, Fields: f,
	})
	level := slog.LevelInfo
	if r.outcome != OutcomeOK && r.outcome != OutcomeSkipped {
		level = slog.LevelWarn
	}
	attrs := []any{"phase", r.phase, "status", r.outcome, "level", levelName(r.level), "dry_run", r.dryRun}
	if r.action != "" {
		attrs = append(attrs, "action", r.action)
	}
	if r.err != nil {
		attrs = append(attrs, "error", f[FieldError])
	}
	e.log.Log(context.Background(), level, "executor: "+msg, attrs...)
}

// cut shortens s to at most n runes.
func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// now is the clock's time, for the countdown's engine calls.
func (e *Executor) now() time.Time { return e.clock.Now() }
