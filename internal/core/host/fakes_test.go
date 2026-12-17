package host_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// The fakes are registered once, under the names tsource, toutput and
// taction. A block picks its behaviour with id, which names a constructor
// the test stored with put.
var instances sync.Map // id -> func() any

func put(t *testing.T, mk func() any) string {
	t.Helper()
	id := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()) + fmt.Sprint("_", nextID.Add(1))
	instances.Store(id, mk)
	t.Cleanup(func() { instances.Delete(id) })
	return id
}

var nextID atomic.Int64

type blockOpts struct {
	ID    string `yaml:"id"`
	Token string `yaml:"token_env"`
}

func build[T any](raw []byte, name string) (T, error) {
	var zero T
	var o blockOpts
	if err := plugin.DecodeOptions(raw, &o); err != nil {
		return zero, err
	}
	mk, ok := instances.Load(o.ID)
	if !ok {
		return zero, fmt.Errorf("%s: no fake with id %q", name, o.ID)
	}
	v := mk.(func() any)()
	if err, isErr := v.(error); isErr {
		return zero, err
	}
	return v.(T), nil
}

func init() {
	plugin.RegisterSource("tsource", func(c plugin.SourceConfig) (plugin.Source, error) {
		seen.Store(c.Name, c)
		return build[plugin.Source](c.Raw, "source")
	})
	plugin.RegisterOutput("toutput", func(c plugin.OutputConfig, _ plugin.Env) (plugin.Output, error) {
		return build[plugin.Output](c.Raw, "output")
	})
	plugin.RegisterAction("taction", func(c plugin.ActionConfig, _ plugin.Env) (plugin.Action, error) {
		return build[plugin.Action](c.Raw, "action")
	})
	plugin.RegisterOutput("tsecret", func(c plugin.OutputConfig, env plugin.Env) (plugin.Output, error) {
		var o blockOpts
		if err := plugin.DecodeOptions(c.Raw, &o); err != nil {
			return nil, err
		}
		if _, ok := env.Lookup(o.Token); !ok {
			return nil, fmt.Errorf("variable %s is not set", o.Token)
		}
		return &fakeOutput{}, nil
	})
	plugin.RegisterSource("tbare", func(c plugin.SourceConfig) (plugin.Source, error) {
		seen.Store("tbare", c)
		return &fakeSource{}, nil
	})
	plugin.RegisterOutput("tpanic", func(plugin.OutputConfig, plugin.Env) (plugin.Output, error) {
		panic("hunter2-secret")
	})
}

// seen holds the SourceConfig the last tsource factory call got, by name.
var seen sync.Map

type closeCounter struct {
	closed atomic.Int32
	err    error
	panics bool
}

func (c *closeCounter) Close() error {
	c.closed.Add(1)
	if c.panics {
		panic("close")
	}
	return c.err
}

type fakeSource struct {
	closeCounter
}

func (*fakeSource) Name() string { return "tsource" }
func (*fakeSource) Read(context.Context) (plugin.Sample, error) {
	return plugin.Sample{}, nil
}

type fakeOutput struct {
	closeCounter
	mu     sync.Mutex
	events []plugin.Event
	handle func(ctx context.Context, ev plugin.Event) error
	// inHandle counts the Handle calls that are running; overlap is set when
	// Close runs while one is.
	inHandle atomic.Int32
	overlap  atomic.Bool
}

func (*fakeOutput) Name() string { return "toutput" }
func (o *fakeOutput) Close() error {
	if o.inHandle.Load() > 0 {
		o.overlap.Store(true)
	}
	return o.closeCounter.Close()
}
func (o *fakeOutput) Handle(ctx context.Context, ev plugin.Event) error {
	o.inHandle.Add(1)
	defer o.inHandle.Add(-1)
	if o.handle != nil {
		if err := o.handle(ctx, ev); err != nil {
			return err
		}
	}
	o.mu.Lock()
	o.events = append(o.events, ev)
	o.mu.Unlock()
	return nil
}
func (o *fakeOutput) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.events)
}

// starterOutput is an output that implements Starter and HealthChecker.
type starterOutput struct {
	fakeOutput
	startErr  error
	healthErr error
	health    func() error
	started   atomic.Bool
}

func (s *starterOutput) Start(context.Context) error {
	s.started.Store(true)
	return s.startErr
}
func (s *starterOutput) Health() error {
	if s.health != nil {
		return s.health()
	}
	return s.healthErr
}

type fakeAction struct {
	closeCounter
	value string
	apply func(ctx context.Context, req plugin.Request) (plugin.Result, error)
}

func (*fakeAction) Name() string { return "taction" }
func (a *fakeAction) Apply(ctx context.Context, req plugin.Request) (plugin.Result, error) {
	if a.apply != nil {
		return a.apply(ctx, req)
	}
	if req.DryRun {
		return plugin.Result{Summary: "would change"}, nil
	}
	prior := a.value
	a.value = "changed"
	return plugin.Result{Summary: "changed", Saved: plugin.State(prior)}, nil
}
func (a *fakeAction) Revert(_ context.Context, saved plugin.State) error {
	a.value = string(saved)
	return nil
}

// cfg parses a config whose plugin blocks are given as YAML text.
func cfg(t *testing.T, sources, outputs, actions string) *config.Config {
	t.Helper()
	text := "version: 1\nsources: [" + sources + "]\n" +
		"rules: [{metric: m, above: 9, for: 2s, level: throttle}]\n" +
		"outputs: [" + outputs + "]\n" +
		"levels: {throttle: {actions: [" + actions + "]}}\n"
	c, err := config.Parse(strings.NewReader(text))
	if err != nil {
		t.Fatalf("config.Parse: %v\n%s", err, text)
	}
	return c
}

func env() plugin.Env {
	return plugin.Env{Lookup: func(string) (string, bool) { return "", false }}
}

func block(typ, id string) string { return fmt.Sprintf("{type: %s, id: %s}", typ, id) }

func asErrors(t *testing.T, err error) config.Errors {
	t.Helper()
	var es config.Errors
	if !errors.As(err, &es) {
		t.Fatalf("error %v is not config.Errors", err)
	}
	return es
}

func newHost(t *testing.T, c *config.Config, opts ...host.Option) *host.Host {
	t.Helper()
	h, err := host.New(c, env(), opts...)
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	return h
}
