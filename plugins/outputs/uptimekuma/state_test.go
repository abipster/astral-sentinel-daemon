package uptimekuma

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// levelEvent is a level change to the given level.
func levelEvent(level int, name string) plugin.Event {
	return plugin.Event{Kind: plugin.EventLevelChange, Level: level, LevelName: name,
		Fields: map[string]string{"name": "level_changed"}}
}

// alertEvent is an alert with the given name, message and detail fields.
func alertEvent(name, msg string, fields map[string]string) plugin.Event {
	f := map[string]string{"name": name}
	for k, v := range fields {
		f[k] = v
	}
	return plugin.Event{Kind: plugin.EventAlert, Message: msg, Fields: f}
}

// recoveryEvent is a recovery with the given name and detail fields.
func recoveryEvent(name string, level int, levelName string, fields map[string]string) plugin.Event {
	f := map[string]string{"name": name}
	for k, v := range fields {
		f[k] = v
	}
	return plugin.Event{Kind: plugin.EventKind("recovery"), Level: level, LevelName: levelName, Fields: f}
}

// queued returns the pushes waiting in the output's queue, and empties it.
func queued(o *Output) []push {
	var out []push
	for {
		select {
		case p := <-o.queue:
			out = append(out, p)
		default:
			return out
		}
	}
}

// TestHandle_ImmediatePushes checks each step: the pushes it must queue, as
// "status|text the message contains". An empty list means no push.
func TestHandle_ImmediatePushes(t *testing.T) {
	steps := []struct {
		name  string
		event plugin.Event
		want  []string
	}{
		{"warn is below down_at", levelEvent(1, "warn"), nil},
		{"throttle goes down", levelEvent(2, "throttle"), []string{"down|throttle:"}},
		{"back to warn goes up", levelEvent(1, "warn"), []string{"up|no pin data"}},
		{"latched goes down", alertEvent("latched", "reseat or replace the cable", nil), []string{"down|reseat or replace the cable"}},
		{"latch cleared goes up", recoveryEvent("latch_cleared", 1, "warn", nil), []string{"up|"}},
		{"power-off countdown", alertEvent("poweroff_start", "", map[string]string{"countdown": "60"}), []string{"down|60"}},
		{"recovered clears power-off", recoveryEvent("recovered", 0, "ok", nil), []string{"up|"}},
		{"signal lost", alertEvent("signal_lost", "", nil), []string{"down|signal_lost"}},
		{"signal restored", recoveryEvent("signal_restored", 0, "ok", nil), []string{"up|"}},
		{"source degraded", alertEvent("source_degraded", "", map[string]string{"source": "hwmon"}), []string{"down|hwmon"}},
		{"source restored", recoveryEvent("source_restored", 0, "ok", map[string]string{"source": "hwmon"}), []string{"up|"}},
		{"informational alert while up pushes nothing", alertEvent("mode_stuck", "", nil), nil},
	}
	o := newTestOutput(t, "http://kuma.invalid/push", nil, nil)
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			if err := o.Handle(context.Background(), s.event); err != nil {
				t.Fatal(err)
			}
			got := queued(o)
			if len(got) != len(s.want) {
				t.Fatalf("got %d pushes %v, want %d %v", len(got), got, len(s.want), s.want)
			}
			for i, w := range s.want {
				status, text, _ := strings.Cut(w, "|")
				if got[i].status != status || !strings.Contains(got[i].msg, text) {
					t.Errorf("push %d = %s %q, want %s containing %q", i, got[i].status, got[i].msg, status, text)
				}
			}
		})
	}
}

// TestHandle_InformationalAlertsDoNotFlap checks that an alert which does not
// set a down state never sends down, and that an alert which clears the last
// down reason sends up.
func TestHandle_InformationalAlertsDoNotFlap(t *testing.T) {
	steps := []struct {
		name  string
		event plugin.Event
		want  []string
	}{
		{"power-off starts", alertEvent("poweroff_start", "", map[string]string{"countdown": "60"}), []string{"down|60"}},
		{"power-off aborts", alertEvent("poweroff_abort", "", nil), []string{"up|"}},
		{"mode stuck while up", alertEvent("mode_stuck", "", nil), nil},
		{"power-off again", alertEvent("poweroff_start", "", map[string]string{"countdown": "30"}), []string{"down|30"}},
		{"mode stuck while down keeps down", alertEvent("mode_stuck", "", nil), []string{"down|mode_stuck"}},
	}
	o := newTestOutput(t, "http://kuma.invalid/push", nil, nil)
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			if err := o.Handle(context.Background(), s.event); err != nil {
				t.Fatal(err)
			}
			got := queued(o)
			if len(got) != len(s.want) {
				t.Fatalf("got %d pushes %v, want %d %v", len(got), got, len(s.want), s.want)
			}
			for i, w := range s.want {
				status, text, _ := strings.Cut(w, "|")
				if got[i].status != status || !strings.Contains(got[i].msg, text) {
					t.Errorf("push %d = %s %q, want %s containing %q", i, got[i].status, got[i].msg, status, text)
				}
			}
		})
	}
}

// TestHandle_AlertWhileDownPushesAgain checks that each alert is pushed, not
// only the first one.
func TestHandle_AlertWhileDownPushesAgain(t *testing.T) {
	o := newTestOutput(t, "http://kuma.invalid/push", nil, nil)
	for range 2 {
		if err := o.Handle(context.Background(), alertEvent("latched", "reseat or replace the cable", nil)); err != nil {
			t.Fatal(err)
		}
	}
	if got := queued(o); len(got) != 2 {
		t.Fatalf("got %d pushes, want 2", len(got))
	}
}

// TestHandle_NeverWaitsAndCountsDrops checks that Handle returns at once with
// no consumer, and that the alerts it cannot queue are counted.
func TestHandle_NeverWaitsAndCountsDrops(t *testing.T) {
	o := newTestOutput(t, "http://kuma.invalid/push", nil, nil)
	start := time.Now()
	for range 1000 {
		if err := o.Handle(context.Background(), alertEvent("latched", "x", nil)); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("1000 Handle calls took %s", d)
	}
	if got, want := o.Dropped(), uint64(1000-queueSize); got != want {
		t.Errorf("Dropped = %d, want %d", got, want)
	}
	if !o.down() {
		t.Error("the state must still be down")
	}
}

func TestDownMessage_IsLevelNameWithDetail(t *testing.T) {
	o := newTestOutput(t, "http://kuma.invalid/push", nil, nil)
	o.levelName = "throttle"
	if got := o.downMsg(); got != "throttle: down" {
		t.Errorf("downMsg without an alert = %q", got)
	}
	o.lastAlert = "latched"
	if got := o.downMsg(); got != "throttle: latched" {
		t.Errorf("downMsg = %q", got)
	}
}

func TestAlertText_IncludesSourceAndCountdown(t *testing.T) {
	ev := alertEvent("poweroff_start", "power off soon", map[string]string{"countdown": "60", "source": "hwmon"})
	got := alertText(ev)
	for _, want := range []string{"poweroff_start", "source hwmon", "countdown 60", "power off soon"} {
		if !strings.Contains(got, want) {
			t.Errorf("alertText = %q, missing %q", got, want)
		}
	}
}

func TestTruncate_CapsInCharacters(t *testing.T) {
	long := strings.Repeat("é", maxMsg+10)
	got := truncate(long, maxMsg)
	if n := len([]rune(got)); n != maxMsg {
		t.Errorf("truncated to %d characters, want %d", n, maxMsg)
	}
	if truncate("short", maxMsg) != "short" {
		t.Error("a short text must be unchanged")
	}
}

func TestMaxPin_OnlyPinCurrents(t *testing.T) {
	best, ok := maxPin(map[string]float64{
		"gpu.pin1.current":    11.8,
		"gpu.pin2.current":    9.2,
		"gpu.pin_current_max": 50,
		"gpu.pin3.voltage":    99,
	})
	if !ok || best != 11.8 {
		t.Errorf("maxPin = %v, %v; want 11.8, true", best, ok)
	}
	if _, ok := maxPin(map[string]float64{"cpu.temp": 40}); ok {
		t.Error("maxPin without pins must report no data")
	}
}
