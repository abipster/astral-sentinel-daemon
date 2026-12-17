// Package host builds the configured plugins, owns their lifecycle and keeps a
// slow or broken plugin from blocking or crashing the daemon (Rule 1). It is
// the one place that wraps plugin calls in queues, timeouts and panic
// recovery.
//
// The package imports no plugin package (Rule 8): plugins register
// themselves with pkg/plugin, and the main package links the built-in ones.
package host

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// Defaults for the options. They are code defaults, not config keys.
const (
	DefaultQueueSize = 64
	DefaultTimeout   = 5 * time.Second
)

// Option changes how a Host is built.
type Option func(*Host)

// WithQueueSize sets the size of each output's event queue. A value below 1
// is ignored.
func WithQueueSize(n int) Option {
	return func(h *Host) {
		if n >= 1 {
			h.queueSize = n
		}
	}
}

// WithTimeout sets how long one plugin call may take. A value of 0 or less
// is ignored.
func WithTimeout(d time.Duration) Option {
	return func(h *Host) {
		if d > 0 {
			h.timeout = d
		}
	}
}

// Host holds the built plugins.
type Host struct {
	queueSize int
	timeout   time.Duration
	log       *slog.Logger

	sources []*sourceEntry
	outputs []*outputEntry
	actions map[config.LevelName][]*ActionHandle

	// mu guards the lifecycle flags and the output queues' close.
	mu       sync.RWMutex
	started  bool
	stopped  bool
	stopErr  error
	stopOnce sync.Once

	workers sync.WaitGroup
	// abort is canceled when Stop gives up draining; it also cancels the
	// Handle calls that are running.
	abort       context.Context
	abortCancel context.CancelFunc
}

// New builds every plugin the config names: sources, outputs and the actions
// of each level. It returns config.Errors with one entry per block that
// cannot be built, and builds nothing for the caller to clean up in that
// case. Nothing is started.
func New(cfg *config.Config, env plugin.Env, opts ...Option) (*Host, error) {
	h := &Host{
		queueSize: DefaultQueueSize,
		timeout:   DefaultTimeout,
		actions:   map[config.LevelName][]*ActionHandle{},
	}
	h.abort, h.abortCancel = context.WithCancel(context.Background())
	for _, o := range opts {
		o(h)
	}
	if env.Logger == nil {
		env.Logger = slog.Default()
	}
	h.log = env.Logger

	var errs config.Errors
	fail := func(path, format string, args ...any) {
		errs = append(errs, &config.ValidationError{Path: path, Message: fmt.Sprintf(format, args...)})
	}
	h.buildSources(cfg, fail)
	h.buildOutputs(cfg, env, fail)
	h.buildActions(cfg, env, fail)
	if len(errs) > 0 {
		_ = h.closeAll() // release what was built before the failure
		return nil, errs
	}
	return h, nil
}

func (h *Host) buildSources(cfg *config.Config, fail func(path, format string, args ...any)) {
	for i, b := range cfg.Sources {
		path := fmt.Sprintf("sources[%d]", i)
		f, ok := plugin.LookupSource(b.Type)
		if !ok {
			fail(path, "%s", unknown("source", b.Type, plugin.SourceNames()))
			continue
		}
		raw, err := sourceOptions(b.Raw)
		if err != nil {
			fail(path, "%v", err)
			continue
		}
		src, err := construct(func() (plugin.Source, error) {
			return f(plugin.SourceConfig{Name: b.Type, Raw: raw})
		})
		if err != nil {
			fail(path, "%v", err)
			continue
		}
		h.sources = append(h.sources, &sourceEntry{entry: newEntry("source", b.Type, path, src), src: src})
	}
}

func (h *Host) buildOutputs(cfg *config.Config, env plugin.Env, fail func(path, format string, args ...any)) {
	for i, b := range cfg.Outputs {
		path := fmt.Sprintf("outputs[%d]", i)
		f, ok := plugin.LookupOutput(b.Type)
		if !ok {
			fail(path, "%s", unknown("output", b.Type, plugin.OutputNames()))
			continue
		}
		out, err := construct(func() (plugin.Output, error) {
			return f(plugin.OutputConfig{Name: b.Type, Raw: b.Raw}, env)
		})
		if err != nil {
			fail(path, "%v", err)
			continue
		}
		h.outputs = append(h.outputs, &outputEntry{
			entry: newEntry("output", b.Type, path, out),
			out:   out,
			queue: make(chan plugin.Event, h.queueSize),
		})
	}
}

func (h *Host) buildActions(cfg *config.Config, env plugin.Env, fail func(path, format string, args ...any)) {
	for _, l := range cfg.Levels {
		for j, b := range l.Actions {
			path := fmt.Sprintf("levels.%s.actions[%d]", l.Name, j)
			f, ok := plugin.LookupAction(b.Type)
			if !ok {
				fail(path, "%s", unknown("action", b.Type, plugin.ActionNames()))
				continue
			}
			// timeout is the host's own key: the action never sees it.
			timeout, raw, err := config.SplitTimeout(b.Raw)
			if err != nil {
				fail(path+".timeout", "%v", err)
				continue
			}
			if timeout == 0 {
				timeout = h.timeout
			}
			act, err := construct(func() (plugin.Action, error) {
				return f(plugin.ActionConfig{Name: b.Type, Raw: raw}, env)
			})
			if err != nil {
				fail(path, "%v", err)
				continue
			}
			h.actions[l.Name] = append(h.actions[l.Name], &ActionHandle{
				entry:   newEntry("action", b.Type, path, act),
				act:     act,
				timeout: timeout,
			})
		}
	}
}

// construct runs a factory and turns a panic into an error. The panic value
// is not shown: it may hold a secret the factory had read.
func construct[T any](f func() (T, error)) (v T, err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("the plugin factory panicked")
		}
	}()
	return f()
}

// unknown words the error for a type that nothing registered.
func unknown(kind, typ string, registered []string) string {
	list := "none are registered"
	if len(registered) > 0 {
		list = "registered: " + strings.Join(registered, ", ")
	}
	return fmt.Sprintf("unknown %s type %q (%s)", kind, typ, list)
}

// Sources returns the built sources, in config order.
func (h *Host) Sources() []plugin.Source {
	out := make([]plugin.Source, len(h.sources))
	for i, s := range h.sources {
		out[i] = s.src
	}
	return out
}

// Actions returns the actions bound to level l, in config order.
func (h *Host) Actions(l config.LevelName) []*ActionHandle {
	return append([]*ActionHandle(nil), h.actions[l]...)
}

// allEntries lists every plugin: outputs, actions, then sources.
func (h *Host) allEntries() []*entry {
	var out []*entry
	for _, o := range h.outputs {
		out = append(out, o.entry)
	}
	for _, l := range config.LevelOrder {
		for _, a := range h.actions[l] {
			out = append(out, a.entry)
		}
	}
	for _, s := range h.sources {
		out = append(out, s.entry)
	}
	return out
}

// Start starts the plugins that implement plugin.Starter and the output
// workers. A starter that fails is marked failed and the rest keep running:
// Start still returns nil. It returns an error only when the host was
// stopped.
func (h *Host) Start(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		return fmt.Errorf("the host is stopped")
	}
	if h.started {
		return nil
	}
	h.started = true
	for _, e := range h.allEntries() {
		e.start(ctx, h.timeout, h.log)
	}
	for _, o := range h.outputs {
		o.workerDone = make(chan struct{})
		h.workers.Add(1)
		go func() {
			defer h.workers.Done()
			o.run(h.timeout, h.abort)
		}()
	}
	return nil
}

// Emit offers an event to every output. It never blocks: when an output's
// queue is full the event is dropped for that output and counted.
func (h *Host) Emit(ev plugin.Event) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, o := range h.outputs {
		if h.stopped {
			o.dropped.Add(1)
			continue
		}
		select {
		case o.queue <- ev:
		default:
			o.dropped.Add(1)
		}
	}
}

// Stop stops accepting events, waits for the queues to drain until ctx is
// done, then closes every plugin: outputs, actions and sources. A Close that
// fails or panics does not stop the others. It returns the joined errors. It
// is safe to call more than once: later calls return the first result.
func (h *Host) Stop(ctx context.Context) error {
	h.stopOnce.Do(func() { h.stopErr = h.stop(ctx) })
	return h.stopErr
}

func (h *Host) stop(ctx context.Context) error {
	defer h.abortCancel()
	h.mu.Lock()
	h.stopped = true
	for _, o := range h.outputs {
		close(o.queue)
	}
	h.mu.Unlock()

	drained := make(chan struct{})
	go func() { h.workers.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-ctx.Done():
		h.abortCancel()
	}
	return h.closeAll()
}

// closeAll closes every plugin and joins the errors. A plugin with a call
// still running in it (a worker inside Handle, an action inside Apply) gets
// one timeout to finish all together; if it does not, it is left open and
// logged, because Close must not run while a call is inside the plugin.
func (h *Host) closeAll() error {
	grace, cancel := context.WithTimeout(context.Background(), h.timeout)
	defer cancel()
	var errs []error
	for _, e := range h.allEntries() {
		if !e.quiet(grace) {
			h.log.Error("plugin left open: a call is still running", "kind", e.kind, "type", e.typ, "path", e.path)
			errs = append(errs, fmt.Errorf("%s: %w", e.path, e.skipClose()))
			continue
		}
		if err := e.close(h.timeout); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.path, err))
		}
	}
	return errors.Join(errs...)
}

// Status reports every plugin, in the order outputs, actions, sources.
// A plugin that implements plugin.HealthChecker is asked for its health.
func (h *Host) Status() []PluginStatus {
	entries := h.allEntries()
	out := make([]PluginStatus, len(entries))
	// The Health calls run together, so a slow one costs one timeout, not
	// one per plugin.
	var wg sync.WaitGroup
	for i, e := range entries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = e.status(h.timeout)
		}()
	}
	wg.Wait()
	return out
}
