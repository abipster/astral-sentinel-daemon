// Package config defines the Astral Sentinel configuration file: its YAML
// format (schema version 1), the strict loader, and Validate, the one
// validation function shared by the file loader, the control API and the
// check command.
//
// The package does no I/O beyond reading what it is handed. Output and action
// blocks are kept opaque (see RawBlock): the plugin host validates their
// per-plugin fields.
package config

import "time"

// SchemaVersion is the only config format version this build accepts.
const SchemaVersion = 1

// Config is a parsed and validated configuration file.
type Config struct {
	// Version is the schema version. It must be SchemaVersion.
	Version int `yaml:"version"`
	// Sources lists the reading sources to enable. An entry is a bare name
	// (Raw is nil) or a mapping with a type key and the source's options.
	Sources []RawBlock `yaml:"sources"`
	// Rules decide when each level is entered.
	Rules []Rule `yaml:"rules"`
	// Levels binds actions to levels, in the fixed order of LevelOrder.
	// A level with no entry has no actions.
	Levels Levels `yaml:"levels"`
	// Outputs are the observability and alarm plugins, kept opaque.
	Outputs []RawBlock `yaml:"outputs"`
	// Targets overrides which workloads the pause action acts on.
	Targets Targets `yaml:"targets"`
	// Settings holds the policy timings and the power-off arming flag.
	Settings Settings `yaml:"settings"`
}

// LevelName names one escalation level.
type LevelName string

// The escalation levels, lowest first. The OK level (0) is implicit: it is
// the state when no rule holds, and it has no entry in the file.
const (
	LevelWarn       LevelName = "warn"
	LevelThrottle   LevelName = "throttle"
	LevelLockClocks LevelName = "lock_clocks"
	LevelPause      LevelName = "pause"
	LevelPoweroff   LevelName = "poweroff"
)

// LevelOrder lists the levels lowest first. Rank returns a level's position
// in this list.
var LevelOrder = []LevelName{LevelWarn, LevelThrottle, LevelLockClocks, LevelPause, LevelPoweroff}

// Rank returns the level number, 1 (warn) to 5 (poweroff), or 0 for a name
// that is not a level.
func (l LevelName) Rank() int {
	for i, name := range LevelOrder {
		if name == l {
			return i + 1
		}
	}
	return 0
}

// Rule enters Level when Metric stays above Above for For.
type Rule struct {
	// Metric is the reading to compare, as a source names it.
	Metric string `yaml:"metric,required"`
	// Above is the threshold. The rule holds while the reading is above it.
	Above float64 `yaml:"above,required"`
	// For is the dwell: how long the rule must hold before Level is entered.
	For time.Duration `yaml:"for,required"`
	// Level is the level the rule enters.
	Level LevelName `yaml:"level,required"`
	// AtLevel, when set, makes the rule apply only while the daemon is
	// already at that level ("still above 9.0 A at level 2"). It must be
	// lower than Level.
	AtLevel LevelName `yaml:"at_level"`
	// And lists further conditions that must hold at the same time.
	And []Condition `yaml:"and"`
	// HardTrip marks a power-off rule that uses
	// settings.poweroff.hard_trip_countdown instead of the normal countdown.
	HardTrip bool `yaml:"hard_trip"`
}

// Condition is an extra comparison inside a rule.
type Condition struct {
	Metric string  `yaml:"metric,required"`
	Above  float64 `yaml:"above,required"`
}

// Level holds the actions bound to one level.
type Level struct {
	// Name is the level, from the key of the levels mapping.
	Name LevelName `yaml:"-"`
	// Actions run when the level is entered, in order. They are kept
	// opaque for the plugin host.
	Actions []RawBlock `yaml:"actions"`
}

// Levels is the levels block. In the file it is a mapping from level name to
// level; Parse returns it as a list in LevelOrder.
type Levels []Level

// Get returns the level with the given name, or false.
func (ls Levels) Get(name LevelName) (Level, bool) {
	for _, l := range ls {
		if l.Name == name {
			return l, true
		}
	}
	return Level{}, false
}

// RawBlock is a plugin block (a source, an output or an action), kept as it
// was written. The plugin host decodes and validates Raw for the plugin named
// by Type. A source written as a bare name has a nil Raw.
type RawBlock struct {
	// Type names the plugin.
	Type string
	// Raw is the whole block, type key included, as YAML. It is nil for a
	// source written as a bare name.
	Raw []byte
}

// Targets overrides the workloads that the pause action acts on.
type Targets struct {
	Include []Target `yaml:"include"`
	Exclude []Target `yaml:"exclude"`
}

// TargetType is the kind of workload a target names.
type TargetType string

// The workload kinds.
const (
	TargetLXC TargetType = "lxc"
	TargetVM  TargetType = "vm"
)

// Target names one workload by type and ID.
type Target struct {
	Type TargetType `yaml:"type,required"`
	ID   int        `yaml:"id,required"`
}

// Settings holds the policy timings and the power-off arming flag.
type Settings struct {
	// SampleInterval is how often the run loop reads the sources and steps
	// the policy engine.
	SampleInterval time.Duration `yaml:"sample_interval"`
	Recovery       Recovery      `yaml:"recovery"`
	Latch          Latch         `yaml:"latch"`
	Poweroff       Poweroff      `yaml:"poweroff"`
}

// The bounds of settings.sample_interval, and its default: 5 Hz.
const (
	DefaultSampleInterval = 200 * time.Millisecond
	MinSampleInterval     = 50 * time.Millisecond
	MaxSampleInterval     = 5 * time.Second
)

// Recovery decides when the daemon steps down one level.
type Recovery struct {
	// Metric is the reading that must stay below Below.
	Metric string `yaml:"metric"`
	// Below is the calm threshold.
	Below float64 `yaml:"below"`
	// Window is how long the reading must stay below Below.
	Window time.Duration `yaml:"window"`
}

// Latch holds the daemon at the throttle level after repeated trips.
type Latch struct {
	// Trips is how many trips to level 2 or higher set the latch.
	Trips int `yaml:"trips"`
	// Window is the period the trips are counted in.
	Window time.Duration `yaml:"window"`
}

// Poweroff configures the power-off step.
type Poweroff struct {
	// Armed turns on the real power-off. When false the step is a dry run.
	Armed bool `yaml:"armed"`
	// Countdown is the cancelable delay before power-off.
	Countdown time.Duration `yaml:"countdown"`
	// HardTripCountdown is the shorter countdown for hard-trip rules.
	HardTripCountdown time.Duration `yaml:"hard_trip_countdown"`
	// CancelHoldoff holds off a new countdown after a cancel.
	CancelHoldoff time.Duration `yaml:"cancel_holdoff"`
}

// DefaultSettings returns the settings used for every key the file leaves
// out. The thresholds are proposals, not calibrated values.
func DefaultSettings() Settings {
	return Settings{
		SampleInterval: DefaultSampleInterval,
		Recovery:       Recovery{Metric: "gpu.pin_current_max", Below: 8.0, Window: 60 * time.Second},
		Latch:          Latch{Trips: 3, Window: 24 * time.Hour},
		Poweroff: Poweroff{
			Armed:             false,
			Countdown:         60 * time.Second,
			HardTripCountdown: 10 * time.Second,
			CancelHoldoff:     10 * time.Minute,
		},
	}
}
