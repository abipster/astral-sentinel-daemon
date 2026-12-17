package dispatch

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// DefaultCooldown is the cooldown when Options.Cooldown is 0. It is a code
// default, not a config key.
const DefaultCooldown = 5 * time.Minute

// ErrBadOptions is returned by New for options that cannot work.
var ErrBadOptions = errors.New("dispatch: bad options")

// Sink is what the dispatcher needs from the plugin host.
type Sink interface {
	// Outputs lists the configured outputs in config order, with their raw
	// block.
	Outputs() []OutputRef
	// EmitTo queues ev for output i without blocking. It reports false when
	// the output queue is full and the event was dropped.
	EmitTo(i int, ev plugin.Event) bool
}

// OutputRef describes one configured output.
type OutputRef struct {
	// Index is the output's position in the config, and the i of EmitTo.
	Index int
	// Type is the output's registered name.
	Type string
	// Raw is the output block as YAML.
	Raw []byte
}

// Options changes how a Dispatcher works.
type Options struct {
	// Cooldown is how long an identical event is suppressed. 0 means
	// DefaultCooldown; a negative value is an error.
	Cooldown time.Duration
}

// OutputStats counts what happened to the events of one output.
type OutputStats struct {
	// Queued counts events the output queue accepted.
	Queued uint64
	// Dropped counts events the output queue refused.
	Dropped uint64
	// Filtered counts events its min_level kept from the output.
	Filtered uint64
}

// Stats counts what the dispatcher did, since New.
type Stats struct {
	// Outputs has one entry per output, in config order.
	Outputs []OutputStats
	// Suppressed counts events held back by dedup and cooldown.
	Suppressed uint64
	// Unknown counts inputs that were not events of the engine or of
	// availability.
	Unknown uint64
}

// Receipt says what one Dispatch call did. The counts of Queued, Dropped and
// Filtered are per event and output.
type Receipt struct {
	// Events holds the events that passed dedup and cooldown, in order.
	Events                                []plugin.Event
	Queued, Dropped, Filtered, Suppressed int
}

type output struct {
	ref     OutputRef
	minRank int // 0: no min_level
}

type dedupKey struct {
	name, subject string
	level         int
}

// Dispatcher maps, filters and fans out events. It is safe for concurrent
// use.
type Dispatcher struct {
	sink     Sink
	cooldown time.Duration
	outputs  []output

	mu    sync.Mutex
	level int
	sent  map[dedupKey]time.Time
	stats Stats
}

// New builds a Dispatcher over the outputs of sink. It reads min_level from
// each output block and returns config.Errors for a bad value, with the path
// outputs[i].min_level. It returns ErrBadOptions for a negative Cooldown.
func New(sink Sink, opt Options) (*Dispatcher, error) {
	if opt.Cooldown < 0 {
		return nil, fmt.Errorf("%w: Cooldown is negative", ErrBadOptions)
	}
	if opt.Cooldown == 0 {
		opt.Cooldown = DefaultCooldown
	}
	var errs config.Errors
	var outs []output
	for _, ref := range sink.Outputs() {
		rank, err := minLevel(ref)
		if err != nil {
			errs = append(errs, err)
		}
		outs = append(outs, output{ref: ref, minRank: rank})
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return &Dispatcher{
		sink: sink, cooldown: opt.Cooldown, outputs: outs,
		sent:  map[dedupKey]time.Time{},
		stats: Stats{Outputs: make([]OutputStats, len(outs))},
	}, nil
}

// minLevel reads min_level from an output block, leniently: other keys are
// ignored. It returns 0 when the key is absent.
func minLevel(ref OutputRef) (int, *config.ValidationError) {
	path := fmt.Sprintf("outputs[%d]", ref.Index)
	var blk struct {
		MinLevel string `yaml:"min_level"`
	}
	if err := yaml.Unmarshal(ref.Raw, &blk); err != nil {
		return 0, &config.ValidationError{Path: path, Message: "the output block is not valid YAML"}
	}
	if blk.MinLevel == "" {
		return 0, nil
	}
	if r := config.LevelName(blk.MinLevel).Rank(); r > 0 {
		return r, nil
	}
	names := make([]string, len(config.LevelOrder))
	for i, l := range config.LevelOrder {
		names[i] = string(l)
	}
	return 0, &config.ValidationError{
		Path:    path + ".min_level",
		Message: fmt.Sprintf("unknown level %q (allowed: %s)", blk.MinLevel, strings.Join(names, ", ")),
	}
}

// Dispatch maps, filters and fans out evs, in order, and returns when every
// output queue has accepted or dropped them. It never waits for delivery.
func (d *Dispatcher) Dispatch(now time.Time, evs ...any) Receipt {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.expire(now)
	var r Receipt
	for _, in := range evs {
		m, after, ok := mapEvent(in, d.level)
		if !ok {
			d.stats.Unknown++
			continue
		}
		d.level = after
		if !d.admit(now, m) {
			d.stats.Suppressed++
			r.Suppressed++
			continue
		}
		r.Events = append(r.Events, m.ev)
		d.fanOut(m.ev, &r)
	}
	return r
}

// Stats returns a copy of the counters.
func (d *Dispatcher) Stats() Stats {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.stats
	s.Outputs = append([]OutputStats(nil), d.stats.Outputs...)
	return s
}

// expire drops the dedup entries older than the cooldown.
func (d *Dispatcher) expire(now time.Time) {
	for k, at := range d.sent {
		if now.Sub(at) >= d.cooldown {
			delete(d.sent, k)
		}
	}
}

// neverSuppressed names the rare, decisive alerts that skip dedup.
var neverSuppressed = map[string]bool{namePoweroffStart: true, namePoweroffAbort: true, nameLatched: true}

// admit applies dedup and cooldown. It reports whether m is to be sent.
func (d *Dispatcher) admit(now time.Time, m mapped) bool {
	if m.ev.Kind == plugin.EventRecovery {
		d.forget(m.forgets)
		return true
	}
	// An escalation is never suppressed: the executor acts on it (Rule 3),
	// and stateful outputs follow the level from these events.
	if m.ev.Kind == plugin.EventLevelChange || neverSuppressed[m.name()] {
		return true
	}
	k := dedupKey{name: m.name(), subject: m.subject, level: m.ev.Level}
	if at, seen := d.sent[k]; seen && now.Sub(at) < d.cooldown {
		return false
	}
	d.sent[k] = now
	return true
}

// forget removes the dedup entries a recovery clears.
func (d *Dispatcher) forget(fs []forget) {
	for k := range d.sent {
		for _, f := range fs {
			if k.name == f.name && (f.subject == "" || k.subject == f.subject) {
				delete(d.sent, k)
			}
		}
	}
}

// fanOut offers ev to every output that passes its min_level.
func (d *Dispatcher) fanOut(ev plugin.Event, r *Receipt) {
	for i, o := range d.outputs {
		st := &d.stats.Outputs[i]
		if ev.Kind != plugin.EventRecovery && ev.Level < o.minRank {
			st.Filtered++
			r.Filtered++
			continue
		}
		if d.sink.EmitTo(o.ref.Index, ev) {
			st.Queued++
			r.Queued++
		} else {
			st.Dropped++
			r.Dropped++
		}
	}
}
