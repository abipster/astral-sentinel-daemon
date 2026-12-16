package plugin_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// fakeSource implements plugin.Source with exported types only.
type fakeSource struct{ name string }

func (f *fakeSource) Name() string { return f.name }
func (f *fakeSource) Read(context.Context) (plugin.Sample, error) {
	return plugin.Sample{At: time.Unix(0, 0), Values: map[string]float64{"x.y": 1}}, nil
}
func (f *fakeSource) Close() error { return nil }

// registerOnce registers a fake under name unless a previous run in the same
// process (go test -count=N) already did; the registry is global.
func registerOnce(name string) {
	if _, ok := plugin.LookupSource(name); !ok {
		plugin.RegisterSource(name, newFake)
	}
}

func newFake(cfg plugin.SourceConfig) (plugin.Source, error) {
	return &fakeSource{name: cfg.Name}, nil
}

func TestSource_FakeNeedsOnlyExportedTypes(t *testing.T) {
	registerOnce("fake-exported")
	f, ok := plugin.LookupSource("fake-exported")
	if !ok {
		t.Fatal("registered source not found")
	}
	src, err := f(plugin.SourceConfig{Name: "fake-exported"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := src.Read(context.Background())
	if err != nil || s.Values["x.y"] != 1 || src.Name() != "fake-exported" {
		t.Fatalf("unexpected result %v %v", s, err)
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestErrors_AreDistinguishable(t *testing.T) {
	all := []error{plugin.ErrDeviceGone, plugin.ErrReadFailed, plugin.ErrReadTimeout, plugin.ErrNotSupported}
	for i, want := range all {
		wrapped := fmt.Errorf("source %q: %w", "fake", want)
		for j, other := range all {
			if got := errors.Is(wrapped, other); got != (i == j) {
				t.Errorf("errors.Is(wrapped %v, %v) = %v", want, other, got)
			}
		}
	}
}

func TestRegistry_Rules(t *testing.T) {
	registerOnce("zz-fake")
	registerOnce("aa-fake")

	if f, ok := plugin.LookupSource("zz-fake"); !ok || f == nil {
		t.Error("registered name not found")
	}
	if _, ok := plugin.LookupSource("no-such-source"); ok {
		t.Error("unknown name found")
	}
	names := plugin.SourceNames()
	if !sort.StringsAreSorted(names) {
		t.Errorf("SourceNames not sorted: %v", names)
	}
	if len(names) < 2 {
		t.Errorf("SourceNames = %v, want both fakes", names)
	}
}

func TestRegistry_Panics(t *testing.T) {
	registerOnce("dup-fake")
	tests := []struct {
		name string
		call func()
	}{
		{"duplicate", func() { plugin.RegisterSource("dup-fake", newFake) }},
		{"empty name", func() { plugin.RegisterSource("", newFake) }},
		{"nil factory", func() { plugin.RegisterSource("nil-fake", nil) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			tt.call()
		})
	}
	if _, ok := plugin.LookupSource("nil-fake"); ok {
		t.Error("a nil factory was registered")
	}
}

func TestMetrics_Names(t *testing.T) {
	tests := map[string]string{
		plugin.PinCurrent(1):            "gpu.pin1.current",
		plugin.PinVoltage(6):            "gpu.pin6.voltage",
		plugin.MetricGPUDriverNVIDIA:    "gpu.driver.nvidia",
		plugin.MetricGPUDriverVFIOPCI:   "gpu.driver.vfio_pci",
		plugin.MetricGPUPower:           "gpu.power",
		plugin.MetricGPUPowerLimit:      "gpu.power_limit",
		plugin.MetricGPUTemperature:     "gpu.temperature",
		plugin.MetricGPUClockGraphics:   "gpu.clock.graphics",
		plugin.MetricGPUThrottleReasons: "gpu.throttle_reasons",
		plugin.MetricPSURail12VCurrent:  "psu.rail12v.current",
		plugin.MetricPSURail12VPower:    "psu.rail12v.power",
		plugin.MetricPSUTemperature:     "psu.temperature",
	}
	for got, want := range tests {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestSample_Fields(t *testing.T) {
	typ := reflect.TypeOf(plugin.Sample{})
	if typ.NumField() != 2 {
		t.Errorf("Sample has %d fields, want 2", typ.NumField())
	}
}
