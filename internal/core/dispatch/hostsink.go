package dispatch

import (
	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// Emitter is the per-output emit of the plugin host (host.Host satisfies it).
type Emitter interface {
	// OutputCount returns the number of built outputs.
	OutputCount() int
	// EmitTo queues ev for output i without blocking; false means dropped.
	EmitTo(i int, ev plugin.Event) bool
}

// HostSink is the Sink over a built host. The host does not keep the output
// blocks, so they come from the config the host was built from.
type HostSink struct {
	emitter Emitter
	cfg     *config.Config
}

// NewHostSink returns a Sink over e for the outputs of cfg.
func NewHostSink(e Emitter, cfg *config.Config) *HostSink {
	return &HostSink{emitter: e, cfg: cfg}
}

// Outputs lists the outputs of the config, in order.
func (s *HostSink) Outputs() []OutputRef {
	refs := make([]OutputRef, 0, len(s.cfg.Outputs))
	for i, b := range s.cfg.Outputs {
		refs = append(refs, OutputRef{Index: i, Type: b.Type, Raw: b.Raw})
	}
	return refs
}

// EmitTo queues ev for output i.
func (s *HostSink) EmitTo(i int, ev plugin.Event) bool { return s.emitter.EmitTo(i, ev) }
