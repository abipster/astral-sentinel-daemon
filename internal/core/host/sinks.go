package host

import "github.com/abipster/astral-sentinel-daemon/pkg/plugin"

// SampleSinks returns the built outputs that implement plugin.SampleSink, in
// config order. The daemon calls Observe on each of them once per tick.
func (h *Host) SampleSinks() []plugin.SampleSink {
	var out []plugin.SampleSink
	for _, o := range h.outputs {
		if s, ok := o.out.(plugin.SampleSink); ok {
			out = append(out, s)
		}
	}
	return out
}
