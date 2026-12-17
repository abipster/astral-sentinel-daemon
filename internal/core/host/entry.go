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

func (e *entry) status(timeout time.Duration) PluginStatus {
	e.mu.Lock()
	state, last, closed := e.state, e.lastErr, e.closed
	e.mu.Unlock()
	if h, ok := e.impl.(plugin.HealthChecker); ok && state == StateRunning && !closed {
		if err := boundedErr(timeout, func(context.Context) error { return h.Health() }); err != nil {
			e.count(err)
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
	// stuck is set while a call that timed out has not returned yet.
	stuck atomic.Bool
}

// run delivers queued events one at a time until the queue is closed and
// empty, or abort is closed.
func (o *outputEntry) run(timeout time.Duration, abort <-chan struct{}) {
	for ev := range o.queue {
		select {
		case <-abort:
			o.dropped.Add(1)
			continue
		default:
		}
		o.deliver(timeout, ev)
	}
}

// deliver makes one bounded Handle call. An output that is failed, or whose
// earlier call is still stuck, does not get the event: calling it again
// would pile up goroutines.
func (o *outputEntry) deliver(timeout time.Duration, ev plugin.Event) {
	o.mu.Lock()
	failed := o.state == StateFailed
	o.mu.Unlock()
	if failed || o.stuck.Load() {
		o.dropped.Add(1)
		return
	}
	finished := make(chan struct{})
	err := boundedErr(timeout, func(ctx context.Context) error {
		defer close(finished)
		return o.out.Handle(ctx, ev)
	})
	if errors.Is(err, ErrTimeout) {
		o.stuck.Store(true)
		go func() { <-finished; o.stuck.Store(false) }()
	}
	o.recordErr(err)
}

// ActionHandle is a built action. Each call runs under the host's timeout and
// panic recovery. The host never calls Apply itself: the executor does.
type ActionHandle struct {
	*entry
	act     plugin.Action
	timeout time.Duration
}

// Name returns the action's registered name.
func (a *ActionHandle) Name() string { return a.act.Name() }

// Apply calls the action's Apply. It returns ErrTimeout or ErrPanic when the
// call does not return in time or panics.
func (a *ActionHandle) Apply(ctx context.Context, req plugin.Request) (plugin.Result, error) {
	res, err := bounded(a.timeout, func(c context.Context) (plugin.Result, error) {
		return a.act.Apply(joinCtx(ctx, c), req)
	})
	a.recordErr(err)
	return res, err
}

// Revert calls the action's Revert, bounded like Apply.
func (a *ActionHandle) Revert(ctx context.Context, saved plugin.State) error {
	err := boundedErr(a.timeout, func(c context.Context) error {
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
