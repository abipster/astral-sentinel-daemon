package host_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// hostWith builds a host with the given outputs and a source.
func hostWith(t *testing.T, opts []host.Option, outs ...*fakeOutput) *host.Host {
	t.Helper()
	s := put(t, func() any { return &fakeSource{} })
	list := ""
	for i, o := range outs {
		id := put(t, func() any { return o })
		if i > 0 {
			list += ", "
		}
		list += block("toutput", id)
	}
	h := newHost(t, cfg(t, "{type: tsource, id: "+s+"}", list, ""), opts...)
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestOutput_SlowOutputNeverBlocksEmit(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	slow := &fakeOutput{handle: func(context.Context, plugin.Event) error { <-release; return nil }}
	h := hostWith(t, []host.Option{host.WithQueueSize(4), host.WithTimeout(time.Minute)}, slow)

	start := time.Now()
	var worst time.Duration
	for range 1000 {
		t0 := time.Now()
		h.Emit(plugin.Event{Kind: plugin.EventSample})
		worst = max(worst, time.Since(t0))
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("1000 Emit calls took %s", d)
	}
	if worst > 50*time.Millisecond {
		t.Errorf("slowest Emit took %s", worst)
	}
	if st := h.Status()[0]; st.Dropped == 0 {
		t.Errorf("dropped = 0, want above zero: %+v", st)
	}
}

func TestOutput_OutputsAreIsolated(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	blocked := &fakeOutput{handle: func(context.Context, plugin.Event) error { <-release; return nil }}
	rec := &fakeOutput{}
	h := hostWith(t, []host.Option{host.WithTimeout(time.Minute)}, blocked, rec)
	for range 20 {
		h.Emit(plugin.Event{})
	}
	deadline := time.Now().Add(5 * time.Second)
	for rec.count() < 20 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if rec.count() != 20 {
		t.Fatalf("recording output got %d events, want 20", rec.count())
	}
}

func TestOutput_TimeoutAndPanicAreCountedAndLaterEventsArrive(t *testing.T) {
	var calls atomic.Int32
	o := &fakeOutput{handle: func(ctx context.Context, _ plugin.Event) error {
		switch calls.Add(1) {
		case 1:
			<-ctx.Done() // exceeds the timeout
			return ctx.Err()
		case 2:
			panic("boom")
		case 3:
			return errors.New("handle failed")
		}
		return nil
	}}
	h := hostWith(t, []host.Option{host.WithTimeout(50 * time.Millisecond)}, o)
	// Emit until the n-th call has happened: right after a timeout the
	// output may still be finishing the stuck call, and drops the event.
	for n := int32(1); n <= 5; n++ {
		waitFor(t, func() bool {
			if calls.Load() < n {
				h.Emit(plugin.Event{})
			}
			return calls.Load() >= n
		})
		// Let the call be recorded before the next event.
		waitFor(t, func() bool { st := h.Status()[0]; return st.Timeouts+st.Panics >= uint64(min(n, 2)) })
	}
	waitFor(t, func() bool { return o.count() >= 2 })
	st := h.Status()[0]
	if st.Timeouts != 1 || st.Panics != 1 {
		t.Errorf("status = %+v, want 1 timeout and 1 panic", st)
	}
	if st.LastError == "" {
		t.Error("no last error recorded")
	}
	stopHost(t, h)
}

func TestOutput_StuckCallIsNotPiledUp(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	o := &fakeOutput{handle: func(context.Context, plugin.Event) error {
		calls.Add(1)
		<-release // ignores ctx
		return nil
	}}
	h := hostWith(t, []host.Option{host.WithTimeout(20 * time.Millisecond)}, o)
	for range 5 {
		h.Emit(plugin.Event{})
		time.Sleep(60 * time.Millisecond)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("Handle was called %d times while stuck, want 1", n)
	}
	close(release)
	waitFor(t, func() bool { h.Emit(plugin.Event{}); return o.count() > 0 })
	stopHost(t, h)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
