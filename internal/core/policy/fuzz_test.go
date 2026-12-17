package policy

import (
	"math"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// FuzzStep drives the preset engine with random readings, ages and cancels.
// It checks Rule 2: a PoweroffStart is only emitted when the known readings
// of that Step put at least one power-off rule above its threshold. It also
// checks that the poweroff level and a running countdown always go together.
func FuzzStep(f *testing.F) {
	f.Add([]byte{0, 200, 200, 200, 200, 200, 200, 0, 0})
	f.Add([]byte{3, 255, 120, 120, 120, 120, 120, 1, 0, 3, 255, 120, 120, 120, 120, 120, 2, 1})
	cfg, err := config.LoadPreset()
	if err != nil {
		f.Fatal(err)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		e, err := New(cfg, DefaultOptions())
		if err != nil {
			t.Fatal(err)
		}
		now := t0
		// Each step uses 9 bytes: time advance, six pin currents, the
		// reading age, and a control byte (gpu.power, cancel).
		for len(data) >= 9 {
			b := data[:9]
			data = data[9:]
			now = now.Add(time.Duration(b[0]%4) * 500 * time.Millisecond)
			r := Readings{}
			age := time.Duration(b[7]%8) * 250 * time.Millisecond
			for n := 1; n <= pinCount; n++ {
				if v := b[n]; v != 0 { // 0 leaves the pin out
					r[plugin.PinCurrent(n)] = Reading{Value: pinValue(v), At: now.Add(-age)}
				}
			}
			if b[8]&1 == 1 {
				r["gpu.power"] = Reading{Value: float64(b[8]), At: now}
			}

			ev := e.Step(now, r)
			if b[8]&2 == 2 {
				ev = append(ev, e.Cancel(now)...)
			}
			if len(eventsOf[PoweroffStart](ev)) > 0 && !poweroffRuleAbove(cfg, Derive(Known(now, r, DefaultStaleAfter))) {
				t.Fatalf("PoweroffStart at %v without a known reading above a poweroff threshold: %+v", now, r)
			}
			st := e.State()
			if (st.Level == config.LevelPoweroff) != (st.Countdown != nil) {
				t.Fatalf("level %q with countdown %+v", st.Level, st.Countdown)
			}
		}
	})
}

// pinValue maps a byte to a current from 0 to about 15 A, with a few
// non-finite values.
func pinValue(b byte) float64 {
	switch b {
	case 1:
		return math.NaN()
	case 2:
		return math.Inf(1)
	}
	return float64(b) * 0.06
}

// poweroffRuleAbove is an independent check: some power-off rule has every
// metric known and strictly above its threshold.
func poweroffRuleAbove(cfg *config.Config, k Readings) bool {
	for _, r := range cfg.Rules {
		if r.Level != config.LevelPoweroff {
			continue
		}
		ok := true
		for _, c := range append([]config.Condition{{Metric: r.Metric, Above: r.Above}}, r.And...) {
			rd, present := k[c.Metric]
			ok = ok && present && rd.Value > c.Above
		}
		if ok {
			return true
		}
	}
	return false
}
