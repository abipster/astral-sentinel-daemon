package policy

import (
	"errors"
	"math"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// LevelOK is the implicit level 0: no rule holds. Its Rank is 0.
const LevelOK config.LevelName = "ok"

// ErrBadOptions is returned by New for invalid Options.
var ErrBadOptions = errors.New("policy: bad options")

// Reading is one metric value with the time it was read.
type Reading struct {
	Value float64
	At    time.Time
}

// Readings maps a metric name to its latest reading. A metric that is absent
// is unknown, never 0.
type Readings map[string]Reading

// FromSamples merges source samples into Readings. When two samples carry the
// same metric, the one with the later At wins; on equal At, the later
// argument wins.
func FromSamples(ss ...plugin.Sample) Readings {
	r := Readings{}
	for _, s := range ss {
		for name, v := range s.Values {
			if old, ok := r[name]; ok && old.At.After(s.At) {
				continue
			}
			r[name] = Reading{Value: v, At: s.At}
		}
	}
	return r
}

// Known returns the readings of r that are known at now: finite, not read
// after now, and at most maxAge old. Everything else is left out.
func Known(now time.Time, r Readings, maxAge time.Duration) Readings {
	k := Readings{}
	for name, rd := range r {
		if isKnown(now, rd, maxAge) {
			k[name] = rd
		}
	}
	return k
}

func isKnown(now time.Time, rd Reading, maxAge time.Duration) bool {
	return finite(rd.Value) && !rd.At.After(now) && now.Sub(rd.At) <= maxAge
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// DefaultStaleAfter is the default Options.StaleAfter: five samples at 5 Hz.
const DefaultStaleAfter = time.Second

// Options tunes the engine. They are not config keys.
type Options struct {
	// StaleAfter is the age past which a reading is unknown. It must be
	// greater than 0.
	StaleAfter time.Duration
}

// DefaultOptions returns the default Options.
func DefaultOptions() Options { return Options{StaleAfter: DefaultStaleAfter} }

// RuleRef names the config rule behind a decision.
type RuleRef struct {
	// Index is the rule's position in config.Config.Rules.
	Index  int
	Metric string
	Above  float64
	For    time.Duration
	Level  config.LevelName
}

func refOf(i int, r config.Rule) RuleRef {
	return RuleRef{Index: i, Metric: r.Metric, Above: r.Above, For: r.For, Level: r.Level}
}

// Countdown is a power-off countdown the engine has started and the executor
// runs.
type Countdown struct {
	// Start is when PoweroffStart was emitted.
	Start time.Time
	// Duration is settings.poweroff.countdown, or hard_trip_countdown for a
	// hard-trip rule.
	Duration time.Duration
	HardTrip bool
	Armed    bool
	Rule     RuleRef
}

// State is a read-only snapshot of the engine.
type State struct {
	Level   config.LevelName
	Latched bool
	// Countdown is set while a power-off countdown runs (Level is poweroff).
	Countdown *Countdown
	// HoldoffUntil is the time before which no new countdown can start, set
	// by Cancel. Zero means no hold-off.
	HoldoffUntil time.Time
}

// levelName returns the name of a level rank, LevelOK for 0.
func levelName(rank int) config.LevelName {
	if rank <= 0 {
		return LevelOK
	}
	return config.LevelOrder[rank-1]
}

// Ranks of the levels the engine treats specially.
var (
	rankThrottle = config.LevelThrottle.Rank()
	rankPause    = config.LevelPause.Rank()
	rankPoweroff = config.LevelPoweroff.Rank()
)
