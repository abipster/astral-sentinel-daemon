package config

import (
	"testing"
	"time"
)

// TestSampleInterval_FromConfig covers the scenario "Interval comes from
// config": the key is read, a missing key gives 200ms, and values outside
// 50ms to 5s fail at settings.sample_interval.
func TestSampleInterval_FromConfig(t *testing.T) {
	t.Run("set", func(t *testing.T) {
		cfg, err := parseString(t, minimal+"settings: {sample_interval: 500ms}\n")
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if got := cfg.Settings.SampleInterval; got != 500*time.Millisecond {
			t.Errorf("SampleInterval = %v, want 500ms", got)
		}
	})

	t.Run("missing key gives the default", func(t *testing.T) {
		cfg, err := parseString(t, minimal)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if got := cfg.Settings.SampleInterval; got != 200*time.Millisecond {
			t.Errorf("SampleInterval = %v, want 200ms", got)
		}
	})

	for _, v := range []string{"10ms", "10s", "0s", "-1s"} {
		t.Run("out of range "+v, func(t *testing.T) {
			_, err := parseString(t, minimal+"settings: {sample_interval: "+v+"}\n")
			wantPath(t, err, "settings.sample_interval")
		})
	}

	for _, d := range []time.Duration{MinSampleInterval, MaxSampleInterval} {
		c := valid()
		c.Settings.SampleInterval = d
		if err := Validate(c); err != nil {
			t.Errorf("Validate(%v) = %v, want nil at the bound", d, err)
		}
	}
}

func TestSampleInterval_PresetSetsIt(t *testing.T) {
	cfg, err := LoadPreset()
	if err != nil {
		t.Fatalf("LoadPreset: %v", err)
	}
	if cfg.Settings.SampleInterval != DefaultSampleInterval {
		t.Errorf("preset SampleInterval = %v, want %v", cfg.Settings.SampleInterval, DefaultSampleInterval)
	}
}
