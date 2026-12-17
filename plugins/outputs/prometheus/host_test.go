package prometheus_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
	_ "github.com/abipster/astral-sentinel-daemon/plugins/outputs/prometheus"
)

type nullSource struct{}

func (nullSource) Name() string                                { return "nullsrc" }
func (nullSource) Read(context.Context) (plugin.Sample, error) { return plugin.Sample{}, nil }
func (nullSource) Close() error                                { return nil }

func init() {
	plugin.RegisterSource("nullsrc", func(plugin.SourceConfig) (plugin.Source, error) { return nullSource{}, nil })
}

func hostFor(t *testing.T, outputs string) *host.Host {
	t.Helper()
	text := "version: 1\nsources: [nullsrc]\n" +
		"rules: [{metric: m, above: 9, for: 2s, level: throttle}]\n" +
		"outputs: [" + outputs + "]\nlevels: {throttle: {actions: []}}\n"
	c, err := config.Parse(strings.NewReader(text))
	if err != nil {
		t.Fatalf("config.Parse: %v\n%s", err, text)
	}
	h, err := host.New(c, plugin.Env{Lookup: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	return h
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

func get(t *testing.T, addr string) string {
	t.Helper()
	resp, err := http.Get("http://" + addr + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestHost_FedByARealHost(t *testing.T) {
	addr := freeAddr(t)
	h := hostFor(t, fmt.Sprintf("{type: prometheus, listen: '%s'}", addr))
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Stop(context.Background()) }()

	sinks := h.SampleSinks()
	if len(sinks) != 1 {
		t.Fatalf("got %d sinks, want 1", len(sinks))
	}
	// What the daemon's feeder does after a tick.
	sinks[0].Observe(plugin.Snapshot{At: time.Unix(1700000000, 0), Level: 2, LevelName: "warn",
		Values: map[string]float64{"gpu.power": 321}})
	body := get(t, addr)
	for _, want := range []string{"astral_gpu_power 321", "astral_level 2"} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}
}

func TestHost_PortInUseFailsOnlyThisOutput(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	good := freeAddr(t)
	h := hostFor(t, fmt.Sprintf("{type: prometheus, listen: '%s'}, {type: prometheus, listen: '%s'}", taken.Addr(), good))
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Stop(context.Background()) }()

	var states []host.State
	for _, st := range h.Status() {
		if st.Kind == "output" {
			states = append(states, st.State)
		}
	}
	if len(states) != 2 || states[0] != host.StateFailed || states[1] != host.StateRunning {
		t.Fatalf("output states = %v, want [failed running]", states)
	}
	if !strings.Contains(get(t, good), "astral_snapshot_timestamp_seconds") {
		t.Error("the second output does not answer")
	}
}
