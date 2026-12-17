package host

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// State is where a plugin is in its life.
type State string

// The states of a plugin.
const (
	StateBuilt     State = "built"     // built, not started
	StateRunning   State = "running"   // started and healthy
	StateFailed    State = "failed"    // Start failed
	StateUnhealthy State = "unhealthy" // Health reported a problem
	StateStopped   State = "stopped"   // closed
)

// PluginStatus is the status of one plugin. Its text never holds a secret.
type PluginStatus struct {
	// Kind is "source", "output" or "action".
	Kind string
	// Type is the plugin's registered name.
	Type string
	// Path is the config path of the block, such as "outputs[1]".
	Path string
	// State is where the plugin is in its life.
	State State
	// LastError is the last error the plugin returned, or "".
	LastError string
	// Dropped counts events an output never got: its queue was full, it had
	// failed, or the host was stopping.
	Dropped uint64
	// Panics counts calls that panicked.
	Panics uint64
	// Timeouts counts calls that did not return in time.
	Timeouts uint64
}

// counters are the numbers a plugin's calls add to.
type counters struct {
	dropped, panics, timeouts atomic.Uint64
}

// count records the outcome of a bounded call.
func (c *counters) count(err error) {
	switch {
	case errors.Is(err, ErrTimeout):
		c.timeouts.Add(1)
	case errors.Is(err, ErrPanic):
		c.panics.Add(1)
	}
}

// entry is what the host keeps for every plugin.
type entry struct {
	kind, typ, path string
	impl            any // the plugin value, for the optional interfaces
	closer          func() error
	counters

	// calls tracks the Handle, Apply or Revert call that is running; health
	// tracks the Health call. A call the host gave up on is still tracked
	// until it returns.
	calls, health inflight
	// workerDone is closed when an output's worker has returned. It is nil
	// for a plugin without a worker, and for an output that was not started.
	workerDone chan struct{}

	mu      sync.Mutex
	state   State
	lastErr string
	closed  bool
}

func newEntry(kind, typ, path string, impl interface{ Close() error }) *entry {
	return &entry{kind: kind, typ: typ, path: path, impl: impl, closer: impl.Close, state: StateBuilt}
}

func (e *entry) setState(s State, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.state = s
	if err != nil {
		e.lastErr = errText(err)
	}
}

func (e *entry) recordErr(err error) {
	e.count(err)
	if err != nil {
		e.mu.Lock()
		e.lastErr = errText(err)
		e.mu.Unlock()
	}
}

// errText is the text kept for an error. A plugin's own error text is
// trusted not to hold a secret (Rule 7).
func errText(err error) string { return err.Error() }

func (e *entry) start(ctx context.Context, timeout time.Duration, log *slog.Logger) {
	s, ok := e.impl.(plugin.Starter)
	if !ok {
		e.setState(StateRunning, nil)
		return
	}
	if err := boundedErr(timeout, func(context.Context) error { return s.Start(ctx) }); err != nil {
		e.count(err)
		e.setState(StateFailed, err)
		log.Error("plugin failed to start", "kind", e.kind, "type", e.typ, "path", e.path, "error", errText(err))
		return
	}
	e.setState(StateRunning, nil)
}

// close closes the plugin once. A panic or a timeout is an error.
func (e *entry) close(timeout time.Duration) error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	e.mu.Unlock()
	err := boundedErr(timeout, func(context.Context) error { return e.closer() })
	e.count(err)
	e.setState(StateStopped, err)
	return err
}

// quiet waits until no call is running in the plugin and its worker has
// returned, or until ctx is done. A plugin that is not quiet must not be
// closed: Close would run while a call is still inside it.
func (e *entry) quiet(ctx context.Context) bool {
	chans := []<-chan struct{}{e.calls.idle(), e.health.idle()}
	if e.workerDone != nil {
		chans = append(chans, e.workerDone)
	}
	for _, c := range chans {
		select {
		case <-c:
			continue
		default:
		}
		select {
		case <-c:
		case <-ctx.Done():
			return false
		}
	}
	return true
}

// skipClose records that the plugin was left open because a call is still
// running in it.
func (e *entry) skipClose() error {
	err := errors.New("not closed: a call is still running in it")
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
	e.setState(StateStopped, err)
	return err
}

func (e *entry) status(timeout time.Duration) PluginStatus {
	e.mu.Lock()
	state, last, closed := e.state, e.lastErr, e.closed
	e.mu.Unlock()
	if h, ok := e.impl.(plugin.HealthChecker); ok && state == StateRunning && !closed {
		// One Health call at a time: a hung one is not asked again.
		var err error
		if end := e.health.begin(); end == nil {
			err = errors.New("the last health check has not returned")
		} else if err = boundedErr(timeout, func(context.Context) error { defer end(); return h.Health() }); err != nil {
			e.count(err)
		}
		if err != nil {
			state, last = StateUnhealthy, errText(err)
		}
	}
	return PluginStatus{
		Kind: e.kind, Type: e.typ, Path: e.path, State: state, LastError: last,
		Dropped: e.dropped.Load(), Panics: e.panics.Load(), Timeouts: e.timeouts.Load(),
	}
}

// sourceEntry is a built source.
type sourceEntry struct {
	*entry
	src plugin.Source
}

// outputEntry is a built output with its queue.
type outputEntry struct {
	*entry
	out   plugin.Output
	queue chan plugin.Event
}

// run delivers queued events one at a time until the queue is closed and
// empty, or abort is done. A Handle call gets abort's cancelation too.
func (o *outputEntry) run(timeout time.Duration, abort context.Context) {
	defer close(o.workerDone)
	for ev := range o.queue {
		if abort.Err() != nil {
			o.dropped.Add(1)
			continue
		}
		o.deliver(abort, timeout, ev)
	}
}

// deliver makes one bounded Handle call. An output that is failed, or whose
// earlier call is still stuck, does not get the event: calling it again
// would pile up goroutines.
func (o *outputEntry) deliver(abort context.Context, timeout time.Duration, ev plugin.Event) {
	o.mu.Lock()
	failed := o.state == StateFailed
	o.mu.Unlock()
	if failed {
		o.dropped.Add(1)
		return
	}
	end := o.calls.begin()
	if end == nil { // an earlier call timed out and is still running
		o.dropped.Add(1)
		return
	}
	_, err := boundedIn(abort, timeout, func(ctx context.Context) (struct{}, error) {
		defer end()
		return struct{}{}, o.out.Handle(ctx, ev)
	})
	o.recordErr(err)
}

// ActionHandle is a built action. Each call runs under the action's timeout
// and panic recovery, and one call runs at a time. The host never calls Apply
// itself: the executor does.
//
// When Apply times out the action may still be running, and it may still
// change the host. The executor must not call Revert(nil) then: it waits
// until Busy is false, takes the late result with LateSaved and reverts with
// that (Rule 5).
type ActionHandle struct {
	*entry
	act     plugin.Action
	timeout time.Duration

	lateMu sync.Mutex
	late   []plugin.State
}

// Name returns the action's registered name.
func (a *ActionHandle) Name() string { return a.act.Name() }

// Timeout is how long one call to the action may take: the `timeout` of its
// config block, or the host's timeout.
func (a *ActionHandle) Timeout() time.Duration { return a.timeout }

// Busy reports whether a call to the action is still running, which is only
// so after a call timed out. Apply and Revert return ErrBusy meanwhile.
func (a *ActionHandle) Busy() bool {
	select {
	case <-a.calls.idle():
		return false
	default:
		return true
	}
}

// LateSaved returns the Saved values of Apply calls that timed out and
// returned afterwards, oldest first, and forgets them. It is empty when there
// are none. To undo them, revert the newest first, so that the oldest, which
// holds the original values, is restored last. Call it once Busy is false.
func (a *ActionHandle) LateSaved() []plugin.State {
	a.lateMu.Lock()
	defer a.lateMu.Unlock()
	out := a.late
	a.late = nil
	return out
}

func (a *ActionHandle) addLate(s plugin.State) {
	if len(s) == 0 {
		return
	}
	a.lateMu.Lock()
	a.late = append(a.late, s)
	a.lateMu.Unlock()
}

// applyCall passes the result of one Apply to the caller, or to LateSaved
// when the caller has given up on it.
type applyCall struct {
	mu        sync.Mutex
	done      bool
	abandoned bool
	saved     plugin.State
}

// Apply calls the action's Apply. It returns ErrTimeout or ErrPanic when the
// call does not return in time or panics, and ErrBusy, without calling the
// action, while an earlier call is still running. After ErrTimeout, see
// LateSaved.
func (a *ActionHandle) Apply(ctx context.Context, req plugin.Request) (plugin.Result, error) {
	end := a.calls.begin()
	if end == nil {
		return plugin.Result{}, ErrBusy
	}
	call := &applyCall{}
	res, err := bounded(a.timeout, func(c context.Context) (plugin.Result, error) {
		defer end()
		r, err := a.act.Apply(joinCtx(ctx, c), req)
		call.mu.Lock()
		call.done, call.saved = true, r.Saved
		if call.abandoned {
			a.addLate(r.Saved)
		}
		call.mu.Unlock()
		return r, err
	})
	if errors.Is(err, ErrTimeout) {
		call.mu.Lock()
		if call.done {
			a.addLate(call.saved)
		} else {
			call.abandoned = true
		}
		call.mu.Unlock()
	}
	a.recordErr(err)
	return res, err
}

// Revert calls the action's Revert, bounded like Apply, and returns ErrBusy
// like Apply.
func (a *ActionHandle) Revert(ctx context.Context, saved plugin.State) error {
	end := a.calls.begin()
	if end == nil {
		return ErrBusy
	}
	err := boundedErr(a.timeout, func(c context.Context) error {
		defer end()
		return a.act.Revert(joinCtx(ctx, c), saved)
	})
	a.recordErr(err)
	return err
}

// joinCtx returns a context that ends when either parent does.
func joinCtx(a, b context.Context) context.Context {
	ctx, cancel := context.WithCancelCause(a)
	// bounded cancels b when it returns, which releases ctx from a.
	context.AfterFunc(b, func() { cancel(context.Cause(b)) })
	return ctx
}

// sourceOptions returns the options of a source block: the block without its
// type key, or nil when nothing else is left. The built-in sources decode
// their options strictly and do not expect the type key.
func sourceOptions(raw []byte) ([]byte, error) {
	if raw == nil {
		return nil, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("the source block is not a mapping")
	}
	m := doc.Content[0]
	kept := m.Content[:0]
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value != "type" {
			kept = append(kept, m.Content[i], m.Content[i+1])
		}
	}
	m.Content = kept
	if len(kept) == 0 {
		return nil, nil
	}
	return yaml.Marshal(m)
}
