package config

import (
	"strings"
	"testing"
	"time"
)

func TestSplitTimeout(t *testing.T) {
	d, rest, err := SplitTimeout([]byte("type: x\ntimeout: 12s\npercent: 70\n"))
	if err != nil || d != 12*time.Second {
		t.Fatalf("d = %v, err = %v", d, err)
	}
	if got := string(rest); strings.Contains(got, "timeout") || !strings.Contains(got, "percent: 70") || !strings.Contains(got, "type: x") {
		t.Errorf("rest = %q, want the block without timeout", got)
	}

	in := []byte("type: x\n")
	if d, rest, err := SplitTimeout(in); d != 0 || err != nil || string(rest) != string(in) {
		t.Errorf("no timeout: %v %q %v", d, rest, err)
	}
	for _, raw := range []string{"{type: x}", "", "- a", ": ["} {
		if d, _, err := SplitTimeout([]byte(raw)); d != 0 || err != nil {
			t.Errorf("%q: %v %v", raw, d, err)
		}
	}
	for _, bad := range []string{"soon", "0m", "-5m", "[1]", "7"} {
		_, _, err := SplitTimeout([]byte("{type: x, timeout: " + bad + "}"))
		if err == nil || strings.Contains(err.Error(), bad) {
			t.Errorf("timeout %q: err = %v, want an error that does not repeat the value", bad, err)
		}
	}
}

func TestValidate_ActionTimeout(t *testing.T) {
	ok := minimal + "levels: {throttle: {actions: [{type: a, timeout: 10s}]}}\n"
	if _, err := parseString(t, ok); err != nil {
		t.Errorf("valid timeout: %v", err)
	}
	_, err := parseString(t, minimal+"levels: {throttle: {actions: [{type: a, timeout: soon}]}}\n")
	if err == nil || !strings.Contains(err.Error(), "levels.throttle.actions[0].timeout") {
		t.Errorf("err = %v, want one at the timeout", err)
	}
}

// The preset must not hold a value that belongs to one setup (Rule 9): the
// hwmon name is a placeholder, so `run` refuses it until it is set.
func TestPreset_HwmonNameIsAPlaceholder(t *testing.T) {
	cfg, err := LoadPreset()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range cfg.Sources {
		if s.Type != "hwmon" {
			continue
		}
		found = true
		if !strings.Contains(string(s.Raw), `name: ""`) {
			t.Errorf("the hwmon block names a device: %s", s.Raw)
		}
	}
	if !found {
		t.Error("the preset has no hwmon source")
	}
}
