package host_test

import (
	"sync/atomic"
	"testing"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// sinkOutput is an output that also implements plugin.SampleSink.
type sinkOutput struct {
	fakeOutput
	observed atomic.Int32
}

func (s *sinkOutput) Observe(plugin.Snapshot) { s.observed.Add(1) }

func TestSampleSinks_OnlyOutputsThatImplementIt(t *testing.T) {
	src := put(t, func() any { return &fakeSource{} })
	plain := &fakeOutput{}
	first, second := &sinkOutput{}, &sinkOutput{}
	list := block("toutput", put(t, func() any { return first })) + ", " +
		block("toutput", put(t, func() any { return plain })) + ", " +
		block("toutput", put(t, func() any { return second }))
	h := newHost(t, cfg(t, "{type: tsource, id: "+src+"}", list, ""))

	sinks := h.SampleSinks()
	if len(sinks) != 2 {
		t.Fatalf("got %d sinks, want 2", len(sinks))
	}
	for _, s := range sinks {
		s.Observe(plugin.Snapshot{})
	}
	if first.observed.Load() != 1 || second.observed.Load() != 1 {
		t.Errorf("observed = %d, %d; want 1, 1 (config order, plain output skipped)",
			first.observed.Load(), second.observed.Load())
	}
	if sinks[0] != plugin.SampleSink(first) || sinks[1] != plugin.SampleSink(second) {
		t.Error("sinks are not in config order")
	}
}

func TestSampleSinks_NoneWhenNoOutputObserves(t *testing.T) {
	h := hostWith(t, nil, &fakeOutput{})
	if n := len(h.SampleSinks()); n != 0 {
		t.Errorf("got %d sinks, want 0", n)
	}
}
