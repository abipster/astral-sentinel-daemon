package dispatch_test

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/availability"
	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/dispatch"
	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// blockOutput never returns from Handle until release is closed.
type blockOutput struct{ release chan struct{} }

func (blockOutput) Name() string { return "dtblock" }
func (o blockOutput) Handle(_ context.Context, _ plugin.Event) error {
	<-o.release
	return nil
}
func (blockOutput) Close() error { return nil }

type okSource struct{}

func (okSource) Name() string { return "dtsource" }
func (okSource) Read(context.Context) (plugin.Sample, error) {
	return plugin.Sample{}, nil
}
func (okSource) Close() error { return nil }

var (
	release     = make(chan struct{})
	registerOne sync.Once
)

func register() {
	registerOne.Do(func() {
		plugin.RegisterSource("dtsource", func(plugin.SourceConfig) (plugin.Source, error) { return okSource{}, nil })
		plugin.RegisterOutput("dtblock", func(plugin.OutputConfig, plugin.Env) (plugin.Output, error) {
			return blockOutput{release: release}, nil
		})
	})
}

func TestDispatch_NeverWaitsForDelivery(t *testing.T) {
	register()
	defer close(release)
	cfg, err := config.Parse(strings.NewReader(`version: 1
sources: [dtsource]
rules: [{metric: m, above: 9, for: 2s, level: throttle}]
outputs: [{type: dtblock, min_level: warn}]
levels: {throttle: {actions: []}}
`))
	if err != nil {
		t.Fatal(err)
	}
	h, err := host.New(cfg, plugin.Env{}, host.WithQueueSize(4), host.WithTimeout(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	d, err := dispatch.New(dispatch.NewHostSink(h, cfg), dispatch.Options{Cooldown: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	var worst time.Duration
	for i := range 1000 {
		at := t0.Add(time.Duration(i) * time.Second)
		start := time.Now()
		d.Dispatch(at, availability.SourceStateChanged{At: at, Source: "s"}, escalate(at, config.LevelThrottle))
		worst = max(worst, time.Since(start))
	}
	if worst > 50*time.Millisecond {
		t.Errorf("slowest Dispatch took %s", worst)
	}
	if st := d.Stats().Outputs[0]; st.Dropped == 0 {
		t.Errorf("no drops counted: %+v", st)
	}
	if h.Status()[0].Dropped == 0 {
		t.Error("the host counted no drops")
	}
}

func TestPackage_ImportsNoPluginAndNoOS(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".").CombinedOutput()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	for _, p := range strings.Fields(string(out)) {
		if strings.Contains(p, "/plugins/") {
			t.Errorf("imports plugin package %s", p)
		}
	}
	direct, err := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}{{join .TestImports "\n"}}`, ".").CombinedOutput()
	if err != nil {
		t.Skipf("go list: %v", err)
	}
	for _, p := range strings.Fields(string(direct)) {
		if p == "os" || p == "time/tick" {
			t.Errorf("imports %s", p)
		}
	}
}
