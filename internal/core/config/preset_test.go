package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestPresetLoads(t *testing.T) {
	cfg, err := LoadPreset()
	if err != nil {
		t.Fatalf("LoadPreset: %v", err)
	}

	// The preset holds all five levels, in order.
	if len(cfg.Levels) != len(LevelOrder) {
		t.Fatalf("preset has %d levels, want %d", len(cfg.Levels), len(LevelOrder))
	}
	for i, l := range cfg.Levels {
		if l.Name != LevelOrder[i] {
			t.Errorf("Levels[%d] = %q, want %q", i, l.Name, LevelOrder[i])
		}
	}

	// Every level is entered by at least one rule, and one rule is the hard trip.
	entered := map[LevelName]bool{}
	hardTrips := 0
	for _, r := range cfg.Rules {
		entered[r.Level] = true
		if r.HardTrip {
			hardTrips++
		}
	}
	for _, l := range LevelOrder {
		if !entered[l] {
			t.Errorf("no rule enters level %q", l)
		}
	}
	if hardTrips != 1 {
		t.Errorf("preset has %d hard-trip rules, want 1", hardTrips)
	}

	// Power-off ships unarmed, with the documented settings.
	if cfg.Settings != DefaultSettings() {
		t.Errorf("preset settings = %+v, want the defaults %+v", cfg.Settings, DefaultSettings())
	}
	if cfg.Settings.Poweroff.Armed {
		t.Error("the preset arms power-off")
	}
	if len(cfg.Targets.Include)+len(cfg.Targets.Exclude) != 0 {
		t.Errorf("the preset names workloads: %+v", cfg.Targets)
	}
}

// TestPresetMatchesExample keeps examples/astral-sentinel.yaml a copy of the
// embedded preset.
func TestPresetMatchesExample(t *testing.T) {
	example, err := os.ReadFile(filepath.Join("..", "..", "..", "examples", "astral-sentinel.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(example, Preset()) {
		t.Fatal("examples/astral-sentinel.yaml differs from internal/core/config/preset.yaml: copy the preset over")
	}
}
