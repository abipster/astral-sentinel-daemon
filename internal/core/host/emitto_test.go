package host_test

import (
	"context"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

func TestEmitTo_DeliversToOneOutput(t *testing.T) {
	a, b := &fakeOutput{}, &fakeOutput{}
	h := hostWith(t, nil, a, b)
	if h.OutputCount() != 2 {
		t.Fatalf("OutputCount = %d", h.OutputCount())
	}
	if !h.EmitTo(1, plugin.Event{Kind: plugin.EventAlert}) {
		t.Fatal("EmitTo reported a drop")
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a.count() != 0 || b.count() != 1 {
		t.Errorf("a got %d, b got %d", a.count(), b.count())
	}
}

func TestEmitTo_FullQueueDropsAndCounts(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	slow := &fakeOutput{handle: func(context.Context, plugin.Event) error { <-release; return nil }}
	h := hostWith(t, []host.Option{host.WithQueueSize(1), host.WithTimeout(time.Minute)}, slow)
	dropped := 0
	for range 20 {
		if !h.EmitTo(0, plugin.Event{}) {
			dropped++
		}
	}
	if dropped == 0 || h.Status()[0].Dropped != uint64(dropped) {
		t.Errorf("dropped %d, status %+v", dropped, h.Status()[0])
	}
}

func TestEmitTo_BadIndexAndStoppedHost(t *testing.T) {
	h := hostWith(t, nil, &fakeOutput{})
	if h.EmitTo(-1, plugin.Event{}) || h.EmitTo(1, plugin.Event{}) {
		t.Error("EmitTo accepted an index that is no output")
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.EmitTo(0, plugin.Event{}) {
		t.Error("EmitTo accepted an event after Stop")
	}
	if h.Status()[0].Dropped != 1 {
		t.Errorf("status = %+v", h.Status()[0])
	}
}
