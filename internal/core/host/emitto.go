package host

import "github.com/abipster/astral-sentinel-daemon/pkg/plugin"

// OutputCount returns the number of built outputs.
func (h *Host) OutputCount() int { return len(h.outputs) }

// EmitTo offers an event to output i, in config order. It never blocks: it
// reports false, and counts a drop, when the queue is full or the host is
// stopping. It also reports false for an index that is not an output.
func (h *Host) EmitTo(i int, ev plugin.Event) bool {
	if i < 0 || i >= len(h.outputs) {
		return false
	}
	o := h.outputs[i]
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.stopped {
		o.dropped.Add(1)
		return false
	}
	select {
	case o.queue <- ev:
		return true
	default:
		o.dropped.Add(1)
		return false
	}
}
