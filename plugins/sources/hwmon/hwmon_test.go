package hwmon_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
	_ "github.com/abipster/astral-sentinel-daemon/plugins/sources/hwmon"
	"github.com/abipster/astral-sentinel-daemon/plugins/sources/internal/hwmonfs/hwmontest"
)

// A corsair-psu style device: attribute names are from the kernel doc,
// values are synthetic round numbers.
func addPSU(tr *hwmontest.Tree, n int) {
	tr.AddDevice(n, "corsairpsu")
	tr.SetAttr(n, "curr2_input", "10000\n")      // 12 V rail, mA
	tr.SetAttr(n, "curr2_crit", "40000\n")       // mA
	tr.SetAttr(n, "power2_input", "120000000\n") // 12 V rail, µW
	tr.SetAttr(n, "temp1_input", "40000\n")      // m°C
	tr.SetAttr(n, "in1_input", "12000\n")        // mV, not mapped by default
}

func newSource(t *testing.T, raw string) plugin.Source {
	t.Helper()
	f, ok := plugin.LookupSource("hwmon")
	if !ok {
		t.Fatal("hwmon is not registered")
	}
	src, err := f(plugin.SourceConfig{Name: "hwmon", Raw: []byte(raw)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = src.Close() })
	return src
}

func psuOpts(tr *hwmontest.Tree, extra string) string {
	return "root: " + tr.HwmonRoot + "\nname: corsairpsu\nbudget: 200ms\nattributes:\n" +
		"  - {file: curr2_input, metric: psu.rail12v.current}\n" +
		"  - {file: power2_input, metric: psu.rail12v.power}\n" + extra
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestHwmon_HealthyReadWithMapping(t *testing.T) {
	tr := hwmontest.New(t)
	addPSU(tr, 0)
	src := newSource(t, psuOpts(tr, ""))
	s, err := src.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Values) != 2 || !near(s.Values[plugin.MetricPSURail12VCurrent], 10) || !near(s.Values[plugin.MetricPSURail12VPower], 120) {
		t.Fatalf("values = %v", s.Values)
	}
	if s.At.IsZero() || src.Name() != "hwmon" {
		t.Error("At or Name wrong")
	}
}

func TestHwmon_DefaultScalesAndOverride(t *testing.T) {
	tr := hwmontest.New(t)
	addPSU(tr, 0)
	tr.SetAttr(0, "fan1_input", "1500\n")
	extra := "  - {file: temp1_input, metric: psu.temperature}\n" +
		"  - {file: in1_input, metric: x.volts}\n" +
		"  - {file: fan1_input, metric: x.fan}\n" +
		"  - {file: curr2_crit, metric: x.crit_scaled, scale: 0.01}\n"
	s, err := newSource(t, psuOpts(tr, extra)).Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{
		plugin.MetricPSUTemperature: 40, "x.volts": 12, "x.fan": 1500, "x.crit_scaled": 400,
	}
	for k, v := range want {
		if !near(s.Values[k], v) {
			t.Errorf("%s = %v, want %v", k, s.Values[k], v)
		}
	}
}

func TestHwmon_CritMappedExplicitly(t *testing.T) {
	tr := hwmontest.New(t)
	addPSU(tr, 0)
	without, err := newSource(t, psuOpts(tr, "")).Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := without.Values["psu.rail12v.current_crit"]; ok {
		t.Error("_crit exposed without a mapping")
	}
	with, err := newSource(t, psuOpts(tr, "  - {file: curr2_crit, metric: psu.rail12v.current_crit}\n")).Read(context.Background())
	if err != nil || !near(with.Values["psu.rail12v.current_crit"], 40) {
		t.Fatalf("got %v, %v", with.Values, err)
	}
}

func TestHwmon_AttributeFails(t *testing.T) {
	tests := []struct {
		name    string
		breakIt func(tr *hwmontest.Tree)
	}{
		{"missing", func(tr *hwmontest.Tree) { tr.RemoveAttr(0, "power2_input") }},
		{"unreadable", func(tr *hwmontest.Tree) { tr.MakeUnreadable(0, "power2_input") }},
		{"not a number", func(tr *hwmontest.Tree) { tr.SetAttr(0, "power2_input", "n/a\n") }},
		{"NaN", func(tr *hwmontest.Tree) { tr.SetAttr(0, "power2_input", "NaN\n") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := hwmontest.New(t)
			addPSU(tr, 0)
			src := newSource(t, psuOpts(tr, ""))
			if _, err := src.Read(context.Background()); err != nil {
				t.Fatal(err)
			}
			tt.breakIt(tr)
			s, err := src.Read(context.Background())
			if !errors.Is(err, plugin.ErrReadFailed) {
				t.Fatalf("got %v", err)
			}
			if s.Values != nil {
				t.Errorf("partial sample: %v", s.Values)
			}
		})
	}
}

func TestHwmon_DeviceVanishesAndReturns(t *testing.T) {
	tr := hwmontest.New(t)
	addPSU(tr, 3)
	src := newSource(t, psuOpts(tr, ""))
	if _, err := src.Read(context.Background()); err != nil {
		t.Fatal(err)
	}
	tr.RemoveDevice(3)
	if _, err := src.Read(context.Background()); !errors.Is(err, plugin.ErrDeviceGone) {
		t.Fatalf("got %v", err)
	}
	// Still gone on the next read, with no stale cached directory.
	if _, err := src.Read(context.Background()); !errors.Is(err, plugin.ErrDeviceGone) {
		t.Fatalf("second read: %v", err)
	}
	tr.AddDevice(1, "unrelated")
	addPSU(tr, 7)
	s, err := src.Read(context.Background())
	if err != nil || !near(s.Values[plugin.MetricPSURail12VCurrent], 10) {
		t.Fatalf("after return: %v, %v", s.Values, err)
	}
}

func TestHwmon_DeviceAbsentAtFirstRead(t *testing.T) {
	tr := hwmontest.New(t)
	src := newSource(t, psuOpts(tr, ""))
	if _, err := src.Read(context.Background()); !errors.Is(err, plugin.ErrDeviceGone) {
		t.Fatalf("got %v", err)
	}
}

func TestHwmon_ReadHangs(t *testing.T) {
	tr := hwmontest.New(t)
	addPSU(tr, 0)
	src := newSource(t, strings.Replace(psuOpts(tr, ""), "200ms", "50ms", 1))
	if _, err := src.Read(context.Background()); err != nil {
		t.Fatal(err)
	}
	tr.BlockAttr(0, "power2_input")
	start := time.Now()
	_, err := src.Read(context.Background())
	if !errors.Is(err, plugin.ErrReadTimeout) {
		t.Fatalf("got %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %v with a 50ms budget", d)
	}
	// While the hung read is outstanding, the next call returns at once.
	start = time.Now()
	if _, err := src.Read(context.Background()); !errors.Is(err, plugin.ErrReadTimeout) || time.Since(start) > 40*time.Millisecond {
		t.Errorf("second read: %v after %v", err, time.Since(start))
	}
}

func TestHwmon_Options(t *testing.T) {
	f, _ := plugin.LookupSource("hwmon")
	attr := "attributes:\n  - {file: temp1_input, metric: psu.temperature}\n"
	tests := []struct {
		name, raw, want string
	}{
		{"no options", "", "name is required"},
		{"no name", attr, "name is required"},
		{"no attributes", "name: x\n", "at least one"},
		{"unknown option", "name: x\nbogus: 1\n" + attr, "invalid options"},
		{"negative budget", "name: x\nbudget: -1s\n" + attr, "budget"},
		{"file with a path", "name: x\nattributes:\n  - {file: ../x, metric: a.b}\n", "plain attribute file"},
		{"empty file", "name: x\nattributes:\n  - {metric: a.b}\n", "plain attribute file"},
		{"no metric", "name: x\nattributes:\n  - {file: temp1_input}\n", "metric is required"},
		{"zero scale", "name: x\nattributes:\n  - {file: temp1_input, metric: a.b, scale: 0}\n", "scale"},
		{"inf scale", "name: x\nattributes:\n  - {file: temp1_input, metric: a.b, scale: .inf}\n", "scale"},
		{"duplicate metric", "name: x\nattributes:\n  - {file: temp1_input, metric: a.b}\n  - {file: temp2_input, metric: a.b}\n", "mapped twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var raw []byte
			if tt.raw != "" {
				raw = []byte(tt.raw)
			}
			_, err := f(plugin.SourceConfig{Name: "hwmon", Raw: raw})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want %q", err, tt.want)
			}
		})
	}
	// A valid config with the default root builds; the device is just absent.
	src, err := f(plugin.SourceConfig{Name: "hwmon", Raw: []byte("name: x\n" + attr)})
	if err != nil {
		t.Fatal(err)
	}
	_ = src.Close()
}

func TestHwmon_StatusFlagsKeepScaleOne(t *testing.T) {
	tr := hwmontest.New(t)
	addPSU(tr, 0)
	tr.SetAttr(0, "temp1_alarm", "1\n")
	tr.SetAttr(0, "power1_alarm", "1\n")
	extra := "  - {file: temp1_alarm, metric: x.alarm_t}\n  - {file: power1_alarm, metric: x.alarm_p}\n"
	s, err := newSource(t, psuOpts(tr, extra)).Read(context.Background())
	if err != nil || s.Values["x.alarm_t"] != 1 || s.Values["x.alarm_p"] != 1 {
		t.Fatalf("got %v, %v", s.Values, err)
	}
}

func TestHwmon_ScaleOverflowFailsTheRead(t *testing.T) {
	tr := hwmontest.New(t)
	addPSU(tr, 0)
	tr.SetAttr(0, "fan1_input", "2\n")
	extra := "  - {file: fan1_input, metric: x.big, scale: 1e308}\n"
	s, err := newSource(t, psuOpts(tr, extra)).Read(context.Background())
	if !errors.Is(err, plugin.ErrReadFailed) || s.Values != nil {
		t.Fatalf("got %v, %v", s.Values, err)
	}
}

func TestHwmon_ReusedNumberOfAnotherDevice(t *testing.T) {
	tr := hwmontest.New(t)
	addPSU(tr, 3)
	src := newSource(t, psuOpts(tr, ""))
	if _, err := src.Read(context.Background()); err != nil {
		t.Fatal(err)
	}
	// hwmon3 is now another device with the same files; ours is at hwmon5.
	tr.RemoveDevice(3)
	tr.AddDevice(3, "otherdevice")
	tr.SetAttr(3, "curr2_input", "99000\n")
	tr.SetAttr(3, "power2_input", "99000000\n")
	addPSU(tr, 5)
	s, err := src.Read(context.Background())
	if err != nil || !near(s.Values[plugin.MetricPSURail12VCurrent], 10) {
		t.Fatalf("read the wrong device: %v, %v", s.Values, err)
	}
}

func TestHwmon_TwoDevicesSameNameHidesPaths(t *testing.T) {
	tr := hwmontest.New(t)
	addPSU(tr, 1)
	addPSU(tr, 2)
	_, err := newSource(t, psuOpts(tr, "")).Read(context.Background())
	if !errors.Is(err, plugin.ErrReadFailed) || strings.Contains(err.Error(), tr.HwmonRoot) {
		t.Fatalf("got %v", err)
	}
}
