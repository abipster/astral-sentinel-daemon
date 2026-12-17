package loop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/internal/core/sdnotify"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// Loop is the sampling loop. Build it with New and run it once with Run.
type Loop struct {
	av    Availability
	eng   Engine
	dsp   Dispatcher
	exe   Executor
	opt   Options
	clock Clock
	log   *slog.Logger

	workers []*worker
	results chan readResp
	round   uint64 // loop goroutine only
	liveReq chan liveReq

	// engMu serialises every engine call and the fan-out of its events.
	engMu     sync.Mutex
	seq       uint64
	closed    bool
	dispatchQ chan dispatchItem
	executeQ  chan executeItem

	dispatched   *progress
	dispatchDone chan struct{}
	executeDone  chan struct{}

	observations chan Observation
	observerDone chan struct{}

	runOnce  sync.Once
	stopping chan struct{} // closed when Run starts to shut down

	statsMu sync.Mutex
	stats   Stats
	lastEnd time.Time // clock time the last tick finished; zero before
	ready   bool
}

// New builds a loop over srcs. It returns ErrBadOptions for a nil
// dependency or a source, or for an Interval or another duration that is
// not greater than 0. Nothing starts until Run.
func New(srcs []plugin.Source, av Availability, eng Engine, dsp Dispatcher, exe Executor, opt Options) (*Loop, error) {
	if av == nil || eng == nil || dsp == nil || exe == nil {
		return nil, fmt.Errorf("%w: availability, engine, dispatcher and executor are required", ErrBadOptions)
	}
	if slices.Contains(srcs, nil) {
		return nil, fmt.Errorf("%w: a source is nil", ErrBadOptions)
	}
	opt, err := withDefaults(opt)
	if err != nil {
		return nil, err
	}
	l := &Loop{
		av: av, eng: eng, dsp: dsp, exe: exe, opt: opt, clock: opt.Clock, log: opt.Logger,
		results:      make(chan readResp, len(srcs)),
		liveReq:      make(chan liveReq),
		dispatchQ:    make(chan dispatchItem, opt.QueueSize),
		executeQ:     make(chan executeItem, opt.QueueSize),
		dispatched:   newProgress(),
		dispatchDone: make(chan struct{}),
		executeDone:  make(chan struct{}),
		observations: make(chan Observation, 1),
		observerDone: make(chan struct{}),
		stopping:     make(chan struct{}),
	}
	for _, s := range srcs {
		l.workers = append(l.workers, &worker{src: s, name: s.Name(), req: make(chan readReq, 1)})
		l.stats.Sources = append(l.stats.Sources, SourceStats{Name: s.Name()})
	}
	return l, nil
}

func withDefaults(opt Options) (Options, error) {
	if opt.Interval <= 0 {
		return opt, fmt.Errorf("%w: Interval must be greater than 0", ErrBadOptions)
	}
	if opt.ReadDeadline < 0 || opt.HealthWindow < 0 || opt.StopTimeout < 0 || opt.NotifyWait < 0 || opt.QueueSize < 0 {
		return opt, fmt.Errorf("%w: negative option", ErrBadOptions)
	}
	if opt.ReadDeadline == 0 {
		opt.ReadDeadline = opt.Interval / 2
	}
	if opt.QueueSize == 0 {
		opt.QueueSize = DefaultQueueSize
	}
	if opt.HealthWindow == 0 {
		opt.HealthWindow = 3 * opt.Interval
	}
	if opt.StopTimeout == 0 {
		opt.StopTimeout = DefaultStopTimeout
	}
	if opt.NotifyWait == 0 {
		opt.NotifyWait = DefaultNotifyWait
	}
	if opt.WatchdogInterval == 0 {
		if d, ok := sdnotify.WatchdogInterval(); ok {
			opt.WatchdogInterval = d
		}
	}
	if opt.Clock == nil {
		opt.Clock = realClock{}
	}
	if opt.Notifier == nil {
		opt.Notifier = sdnotify.Default{}
	}
	if opt.Logger == nil {
		opt.Logger = slog.Default()
	}
	return opt, nil
}

// Run ticks until ctx is done, then shuts down: it stops ticking, sends
// STOPPING=1, flushes the consumer queues, shuts the executor down (which
// reverts the applied actions) and runs the Teardown steps, all within
// StopTimeout. It returns the joined shutdown errors, nil on a clean stop.
// A second call returns ErrStopped at once.
func (l *Loop) Run(ctx context.Context) error {
	err := ErrStopped
	l.runOnce.Do(func() { err = l.run(ctx) })
	return err
}

func (l *Loop) run(ctx context.Context) error {
	for i, w := range l.workers {
		go w.run(i, l.results)
	}
	go l.runDispatcher()
	go l.runExecutor()
	go l.runObserver()
	stopWatchdog := make(chan struct{})
	watchdogDone := make(chan struct{})
	go l.runWatchdog(stopWatchdog, watchdogDone)

	ticker := l.clock.NewTicker(l.opt.Interval)
	for {
		select {
		case <-ctx.Done():
			ticker.Stop()
			close(stopWatchdog)
			<-watchdogDone
			return l.shutdown()
		case <-ticker.C():
			l.tick()
		case req := <-l.liveReq:
			req.reply <- l.liveRound(req.ctx)
		}
	}
}

// tick reads the sources, steps the engine and fans out the events.
func (l *Loop) tick() {
	start := l.clock.Now()
	results := l.readRound(l.opt.ReadDeadline)
	// The tick's time is taken after the reads, not at start: a source
	// stamps Sample.At with the clock inside Read, so a time taken before
	// the reads is older than every reading, and the engine would drop them
	// all as read in the future. start only measures the latency.
	now := l.clock.Now()
	out := l.av.Step(now, results)
	readings := policy.FromSamples(out.Samples...)

	l.engMu.Lock()
	evs := l.eng.Step(now, readings)
	state := l.eng.State()
	l.fanOutLocked(now, out.Events, evs)
	l.engMu.Unlock()

	end := l.clock.Now()
	stats := l.recordTick(end.Sub(start), end)
	if !l.ready {
		l.ready = true
		l.notify(sdnotify.Ready)
	}
	l.observe(Observation{
		At: now, Readings: policy.Derive(readings), Engine: state, Availability: out.Status, Stats: stats,
	})
}

// recordTick adds one tick's latency to the stats and returns a copy.
func (l *Loop) recordTick(lat time.Duration, end time.Time) Stats {
	l.statsMu.Lock()
	defer l.statsMu.Unlock()
	s := &l.stats
	s.Ticks++
	s.Last = lat
	s.Sum += lat
	s.Max = max(s.Max, lat)
	if lat > l.opt.Interval {
		s.Overruns++
	}
	l.lastEnd = end
	return l.statsLocked()
}

// Stats returns a copy of the counters.
func (l *Loop) Stats() Stats {
	l.statsMu.Lock()
	defer l.statsMu.Unlock()
	return l.statsLocked()
}

func (l *Loop) statsLocked() Stats {
	s := l.stats
	s.Sources = slices.Clone(l.stats.Sources)
	return s
}

// observe offers o to the observer without blocking. A pending observation
// the observer has not taken yet is replaced: the observer always gets the
// latest one.
func (l *Loop) observe(o Observation) {
	if l.opt.Observer == nil {
		return
	}
	select {
	case l.observations <- o:
		return
	default:
	}
	select {
	case <-l.observations:
		l.countDroppedObservation()
	default:
	}
	select {
	case l.observations <- o:
	default:
		l.countDroppedObservation()
	}
}

func (l *Loop) countDroppedObservation() {
	l.statsMu.Lock()
	l.stats.DroppedObservations++
	l.statsMu.Unlock()
}

func (l *Loop) runObserver() {
	defer close(l.observerDone)
	for o := range l.observations {
		l.callObserver(o)
	}
}

func (l *Loop) callObserver(o Observation) {
	if l.opt.Observer == nil {
		return
	}
	defer l.recoverAs("observer")
	l.opt.Observer.Observe(o)
}

// runWatchdog sends WATCHDOG=1 every WatchdogInterval while the loop is
// healthy: a tick finished within HealthWindow. A source that fails does
// not make the loop unhealthy; a loop that hangs does.
func (l *Loop) runWatchdog(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	if l.opt.WatchdogInterval <= 0 {
		return
	}
	t := l.clock.NewTicker(l.opt.WatchdogInterval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C():
			if l.healthy() {
				l.notify(sdnotify.Watchdog)
			}
		}
	}
}

func (l *Loop) healthy() bool {
	l.statsMu.Lock()
	last := l.lastEnd
	l.statsMu.Unlock()
	return !last.IsZero() && l.clock.Now().Sub(last) <= l.opt.HealthWindow
}

// notify sends state. An error is logged, never fatal.
func (l *Loop) notify(state string) {
	if _, err := l.opt.Notifier.Notify(state); err != nil {
		l.log.Warn("loop: sd_notify failed", "state", state, "error", err)
	}
}

// shutdown stops the loop. The consumer queues get half of StopTimeout to
// flush, so the executor and the teardown steps always have time left.
func (l *Loop) shutdown() error {
	close(l.stopping)
	l.notify(sdnotify.Stopping)

	l.engMu.Lock()
	l.closed = true
	close(l.dispatchQ)
	close(l.executeQ)
	l.engMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), l.opt.StopTimeout)
	defer cancel()
	flushCtx, flushCancel := context.WithTimeout(ctx, l.opt.StopTimeout/2)
	defer flushCancel()
	var errs []error
	if !waitAll(flushCtx, l.dispatchDone, l.executeDone) {
		l.log.Error("loop: a consumer did not finish its queue in time")
	}
	if err := bounded(ctx, l.exe.Shutdown); err != nil {
		errs = append(errs, fmt.Errorf("executor: %w", err))
	}
	for _, td := range l.opt.Teardown {
		if err := bounded(ctx, td); err != nil {
			errs = append(errs, err)
		}
	}
	for _, w := range l.workers {
		close(w.req)
	}
	close(l.observations)
	return errors.Join(errs...)
}

// waitAll reports whether every channel closed before ctx was done.
func waitAll(ctx context.Context, chans ...<-chan struct{}) bool {
	for _, c := range chans {
		select {
		case <-c:
		case <-ctx.Done():
			return false
		}
	}
	return true
}

// bounded runs f and stops waiting for it when ctx is done, even if f does
// not honour ctx. f is started even when ctx is already done, so a later
// shutdown step is always attempted. A panic in f is an error.
func bounded(ctx context.Context, f func(context.Context) error) error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("panic: %v", r)
			}
		}()
		done <- f(ctx)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// liveDeadline is the read deadline of a live read: ReadDeadline, or less
// if ctx ends sooner.
func (l *Loop) liveDeadline(ctx context.Context) time.Duration {
	d := l.opt.ReadDeadline
	if dl, ok := ctx.Deadline(); ok {
		d = min(d, time.Until(dl))
	}
	return max(d, time.Millisecond)
}

// liveRound reads every source for the final check and passes the results
// through availability, as a tick does, so the check never uses a reading
// the tick would ignore, such as a GPU source while the mode is switching.
// The availability events go to the dispatcher. It runs on the loop
// goroutine only.
func (l *Loop) liveRound(ctx context.Context) policy.Readings {
	results := l.readRound(l.liveDeadline(ctx))
	now := l.clock.Now() // after the reads, as in tick
	out := l.av.Step(now, results)
	l.engMu.Lock()
	l.fanOutLocked(now, out.Events, nil)
	l.engMu.Unlock()
	return policy.FromSamples(out.Samples...)
}

// ReadLive reads every source now, on the loop goroutine between ticks, and
// returns the readings availability lets through. A failed or hidden read is
// absent, never 0: with nothing usable the readings are empty, and the final
// check fails safe (Rule 2). It implements the executor's LiveReader.
func (l *Loop) ReadLive(ctx context.Context) (policy.Readings, error) {
	req := liveReq{ctx: ctx, reply: make(chan policy.Readings, 1)}
	select {
	case l.liveReq <- req:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-l.stopping:
		return nil, ErrStopped
	}
	select {
	case r := <-req.reply:
		return r, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// CancelEngine runs Engine.Cancel serialised with Step and fans out its
// events. It is the executor's Deps.CancelEngine.
func (l *Loop) CancelEngine(now time.Time) error {
	return l.engineCall(now, func() []policy.Event { return l.eng.Cancel(now) })
}

// EndCountdown runs Engine.CountdownEnded serialised with Step and fans out
// its events. It is the executor's Deps.EndCountdown.
func (l *Loop) EndCountdown(now time.Time, reason string) error {
	return l.engineCall(now, func() []policy.Event { return l.eng.CountdownEnded(now, reason) })
}

func (l *Loop) engineCall(now time.Time, call func() []policy.Event) error {
	l.engMu.Lock()
	defer l.engMu.Unlock()
	if l.closed {
		return ErrStopped
	}
	l.fanOutLocked(now, nil, call())
	return nil
}

// EngineState returns the engine's state, serialised with Step.
func (l *Loop) EngineState() policy.State {
	l.engMu.Lock()
	defer l.engMu.Unlock()
	return l.eng.State()
}
