package looptest_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/loop/looptest"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func TestClock_TickersDropForASlowReceiver(t *testing.T) {
	c := looptest.NewClock(t0)
	tk := c.NewTicker(time.Second)
	if !c.WaitTickers(1, time.Second) || c.Tickers() != 1 {
		t.Fatal("ticker not registered")
	}
	c.Advance(500 * time.Millisecond)
	select {
	case <-tk.C():
		t.Fatal("ticked early")
	default:
	}
	c.Advance(3 * time.Second) // three periods: one tick, the rest dropped
	if got := <-tk.C(); !got.Equal(t0.Add(3500 * time.Millisecond)) {
		t.Errorf("tick at %v", got)
	}
	c.Advance(400 * time.Millisecond)
	select {
	case <-tk.C():
		t.Error("ticked before its next period at 4s")
	default:
	}
	c.Advance(100 * time.Millisecond)
	<-tk.C()
	tk.Stop()
	if c.Tickers() != 0 || !c.Now().Equal(t0.Add(4*time.Second)) {
		t.Errorf("tickers = %d, now = %v", c.Tickers(), c.Now())
	}
	defer func() {
		if recover() == nil {
			t.Error("NewTicker(0) did not panic")
		}
	}()
	c.NewTicker(0)
}

func TestClock_Timers(t *testing.T) {
	c := looptest.NewClock(t0)
	late := c.NewTimer(2 * time.Second)
	early := c.NewTimer(time.Second)
	stopped := c.NewTimer(time.Second)
	if !stopped.Stop() || stopped.Stop() || c.Timers() != 2 {
		t.Fatalf("Stop: timers = %d", c.Timers())
	}
	c.Advance(time.Second)
	if got := <-early.C(); !got.Equal(t0.Add(time.Second)) {
		t.Errorf("early fired at %v", got)
	}
	select {
	case <-late.C():
		t.Fatal("late fired early")
	default:
	}
	c.Advance(time.Second)
	<-late.C()
	if late.Stop() || c.Timers() != 0 {
		t.Error("a fired timer is still pending")
	}
	now := c.NewTimer(0)
	<-now.C()
}

func TestNotifier_Records(t *testing.T) {
	n := &looptest.Notifier{}
	if ok, err := n.Notify("READY=1"); !ok || err != nil {
		t.Fatalf("Notify = %v, %v", ok, err)
	}
	n.Err = errors.New("x")
	if ok, err := n.Notify("READY=1"); ok || err == nil {
		t.Fatalf("Notify with Err = %v, %v", ok, err)
	}
	if n.Count("READY=1") != 2 || len(n.States()) != 2 {
		t.Errorf("states = %v", n.States())
	}
}

func TestSource_Scripted(t *testing.T) {
	s := looptest.NewSource("s", func() time.Time { return t0 }, map[string]float64{"a": 1})
	got, err := s.Read(context.Background())
	if err != nil || got.Values["a"] != 1 || !got.At.Equal(t0) || s.Name() != "s" {
		t.Fatalf("Read = %+v, %v", got, err)
	}
	got.Values["a"] = 9 // the caller gets its own map
	s.Set(map[string]float64{"b": 2})
	if got, _ := s.Read(context.Background()); got.Values["b"] != 2 || len(got.Values) != 1 {
		t.Errorf("after Set: %+v", got)
	}
	f := &looptest.Source{SourceName: "f", ReadFunc: func(context.Context) (plugin.Sample, error) {
		return plugin.Sample{}, plugin.ErrReadFailed
	}}
	if _, err := f.Read(context.Background()); !errors.Is(err, plugin.ErrReadFailed) {
		t.Errorf("ReadFunc err = %v", err)
	}
	if (&looptest.Source{}).Close() != nil || s.Reads() != 2 || f.Reads() != 1 {
		t.Errorf("reads = %d, %d", s.Reads(), f.Reads())
	}
	if _, err := (&looptest.Source{}).Read(context.Background()); err != nil {
		t.Errorf("zero Source Read = %v", err)
	}
	if looptest.WaitFor(10*time.Millisecond, func() bool { return false }) {
		t.Error("WaitFor of a false condition = true")
	}
}
