package policy

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// tRead is the read time of the readings in these tests.
var tRead = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func TestDerive(t *testing.T) {
	old := tRead.Add(-time.Second)
	six := func(vals ...float64) Readings {
		r := Readings{}
		for i, v := range vals {
			r[plugin.PinCurrent(i+1)] = Reading{Value: v, At: tRead}
			r[plugin.PinVoltage(i+1)] = Reading{Value: 12 - v/10, At: tRead}
		}
		return r
	}

	t.Run("all six pins", func(t *testing.T) {
		in := six(7, 8, 9, 6, 7.5, 7)
		in[plugin.PinCurrent(4)] = Reading{Value: 6, At: old}
		d := Derive(in)
		want := map[string]Reading{
			MetricPinCurrentMax: {Value: 9, At: old},
			MetricPinSpread:     {Value: 3, At: old},
			MetricPinVoltageMin: {Value: 12 - 0.9, At: tRead},
		}
		for name, w := range want {
			if got, ok := d[name]; !ok || math.Abs(got.Value-w.Value) > 1e-9 || !got.At.Equal(w.At) {
				t.Errorf("%s = %+v (present %v), want %+v", name, got, ok, w)
			}
		}
		if len(in) != 12 {
			t.Error("Derive changed its input")
		}
	})

	tests := []struct {
		name   string
		in     Readings
		absent []string
	}{
		{"no pins", Readings{}, []string{MetricPinCurrentMax, MetricPinSpread, MetricPinVoltageMin}},
		{"five pins", func() Readings {
			r := six(1, 2, 3, 4, 5, 6)
			delete(r, plugin.PinCurrent(6))
			delete(r, plugin.PinVoltage(3))
			return r
		}(), []string{MetricPinCurrentMax, MetricPinSpread, MetricPinVoltageMin}},
		{"a NaN pin", func() Readings {
			r := six(1, 2, 3, 4, 5, 6)
			r[plugin.PinCurrent(2)] = Reading{Value: math.NaN(), At: tRead}
			return r
		}(), []string{MetricPinCurrentMax, MetricPinSpread}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := Derive(tc.in)
			for _, m := range tc.absent {
				if _, ok := d[m]; ok {
					t.Errorf("%s present, want absent", m)
				}
			}
		})
	}

	t.Run("a derived metric in the input is kept", func(t *testing.T) {
		in := six(7, 7, 7, 7, 7, 7)
		in[MetricPinCurrentMax] = Reading{Value: 42, At: old}
		if got := Derive(in)[MetricPinCurrentMax]; got.Value != 42 || !got.At.Equal(old) {
			t.Errorf("injected max = %+v, want kept", got)
		}
		inj := Readings{MetricPinSpread: {Value: 5, At: tRead}}
		if got := Derive(inj); !reflect.DeepEqual(got, inj) {
			t.Errorf("Derive(only a derived metric) = %+v", got)
		}
	})
}

func TestFromSamples(t *testing.T) {
	later := tRead.Add(time.Second)
	got := FromSamples(
		plugin.Sample{At: later, Values: map[string]float64{"a": 1, "b": 1}},
		plugin.Sample{At: tRead, Values: map[string]float64{"a": 2, "c": 2}},
		plugin.Sample{At: later, Values: map[string]float64{"b": 3}},
		plugin.Sample{At: tRead},
	)
	want := Readings{
		"a": {Value: 1, At: later}, // the older sample does not win
		"b": {Value: 3, At: later}, // equal At: the later argument wins
		"c": {Value: 2, At: tRead},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FromSamples = %+v, want %+v", got, want)
	}
	if r := FromSamples(); len(r) != 0 {
		t.Errorf("FromSamples() = %+v, want empty", r)
	}
}

func TestKnown(t *testing.T) {
	maxAge := time.Second
	in := Readings{
		"fresh":  {Value: 1, At: tRead},
		"edge":   {Value: 1, At: tRead.Add(-maxAge)},
		"stale":  {Value: 1, At: tRead.Add(-maxAge - time.Nanosecond)},
		"future": {Value: 1, At: tRead.Add(time.Nanosecond)},
		"nan":    {Value: math.NaN(), At: tRead},
		"-inf":   {Value: math.Inf(-1), At: tRead},
	}
	got := Known(tRead, in, maxAge)
	want := Readings{"fresh": in["fresh"], "edge": in["edge"]}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Known = %+v, want %+v", got, want)
	}
}

func TestLevelName(t *testing.T) {
	if levelName(0) != LevelOK || LevelOK.Rank() != 0 {
		t.Errorf("rank 0 is %q", levelName(0))
	}
	if levelName(rankPoweroff) != "poweroff" {
		t.Errorf("rank %d is %q", rankPoweroff, levelName(rankPoweroff))
	}
}
