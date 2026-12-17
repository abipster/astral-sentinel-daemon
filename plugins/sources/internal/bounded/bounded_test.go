package bounded_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
	"github.com/abipster/astral-sentinel-daemon/plugins/sources/internal/bounded"
)

func ok() (plugin.Sample, error) {
	return plugin.Sample{Values: map[string]float64{"a.b": 2}}, nil
}

func TestBounded_Healthy(t *testing.T) {
	r := bounded.New(time.Second)
	defer r.Close()
	s, err := r.Do(context.Background(), ok)
	if err != nil || s.Values["a.b"] != 2 {
		t.Fatalf("got %v, %v", s, err)
	}
	want := errors.New("boom")
	if _, err := r.Do(context.Background(), func() (plugin.Sample, error) { return plugin.Sample{}, want }); !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func TestBounded_DefaultBudget(t *testing.T) {
	r := bounded.New(0)
	defer r.Close()
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	_, err := r.Do(context.Background(), func() (plugin.Sample, error) { <-release; return plugin.Sample{}, nil })
	if !errors.Is(err, plugin.ErrReadTimeout) || time.Since(start) > 2*time.Second {
		t.Fatalf("got %v after %v", err, time.Since(start))
	}
}

func TestBounded_ReadTimesOut(t *testing.T) {
	r := bounded.New(50 * time.Millisecond)
	defer r.Close()
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	_, err := r.Do(context.Background(), func() (plugin.Sample, error) { <-release; return plugin.Sample{}, nil })
	if !errors.Is(err, plugin.ErrReadTimeout) {
		t.Fatalf("got %v", err)
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("took %v, budget was 50ms", d)
	}
}

func TestBounded_NoPileUp(t *testing.T) {
	r := bounded.New(20 * time.Millisecond)
	defer r.Close()
	release := make(chan struct{})
	var calls atomic.Int32
	blocked := func() (plugin.Sample, error) {
		calls.Add(1)
		<-release
		return plugin.Sample{Values: map[string]float64{"late": 1}}, nil
	}
	if _, err := r.Do(context.Background(), blocked); !errors.Is(err, plugin.ErrReadTimeout) {
		t.Fatalf("first call: %v", err)
	}
	start := time.Now()
	if _, err := r.Do(context.Background(), blocked); !errors.Is(err, plugin.ErrReadTimeout) {
		t.Fatalf("second call: %v", err)
	}
	if time.Since(start) > 15*time.Millisecond {
		t.Errorf("second call did not return at once: %v", time.Since(start))
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d reads started, want 1", n)
	}

	close(release)
	var s plugin.Sample
	var err error
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s, err = r.Do(context.Background(), ok)
		if !errors.Is(err, plugin.ErrReadTimeout) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || s.Values["a.b"] != 2 || s.Values["late"] != 0 {
		t.Fatalf("after the old read returned: %v, %v", s, err)
	}
}

func TestBounded_ContextCanceled(t *testing.T) {
	r := bounded.New(5 * time.Second)
	defer r.Close()
	ctx, cancel := context.WithCancel(context.Background())
	release := make(chan struct{})
	defer close(release)
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	_, err := r.Do(ctx, func() (plugin.Sample, error) { <-release; return plugin.Sample{}, nil })
	if !errors.Is(err, plugin.ErrReadTimeout) {
		t.Fatalf("got %v", err)
	}
}

func TestBounded_ContextAlreadyCanceled(t *testing.T) {
	r := bounded.New(time.Second)
	defer r.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Either the read runs or the cancel wins; neither may hang or panic.
	_, err := r.Do(ctx, ok)
	if err != nil && !errors.Is(err, plugin.ErrReadTimeout) {
		t.Fatalf("got %v", err)
	}
	// The reader must be usable afterwards.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, err = r.Do(context.Background(), ok); err == nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("reader stuck busy: %v", err)
}

func TestBounded_PanicBecomesError(t *testing.T) {
	r := bounded.New(time.Second)
	defer r.Close()
	_, err := r.Do(context.Background(), func() (plugin.Sample, error) { panic("x") })
	if !errors.Is(err, plugin.ErrReadFailed) {
		t.Fatalf("got %v", err)
	}
	if _, err := r.Do(context.Background(), ok); err != nil {
		t.Fatalf("after panic: %v", err)
	}
}

func TestBounded_Closed(t *testing.T) {
	r := bounded.New(time.Second)
	r.Close()
	r.Close()
	_, err := r.Do(context.Background(), ok)
	if err == nil {
		t.Fatal("Do after Close succeeded")
	}
}

func TestBounded_BackToBackReadsNeverFalseTimeout(t *testing.T) {
	r := bounded.New(time.Second)
	defer r.Close()
	for i := 0; i < 20000; i++ {
		if _, err := r.Do(context.Background(), ok); err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
	}
}
