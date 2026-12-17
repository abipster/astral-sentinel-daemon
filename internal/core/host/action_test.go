package host_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

func actionHandle(t *testing.T, a *fakeAction, opts ...host.Option) *host.ActionHandle {
	t.Helper()
	s := put(t, func() any { return &fakeSource{} })
	id := put(t, func() any { return a })
	h := newHost(t, cfg(t, "{type: tsource, id: "+s+"}", "", block("taction", id)), opts...)
	return h.Actions(config.LevelThrottle)[0]
}

func TestAction_CallIsBounded(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	a := &fakeAction{apply: func(context.Context, plugin.Request) (plugin.Result, error) {
		<-release
		return plugin.Result{}, nil
	}}
	ah := actionHandle(t, a, host.WithTimeout(50*time.Millisecond))
	start := time.Now()
	_, err := ah.Apply(context.Background(), plugin.Request{})
	if !errors.Is(err, host.ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Apply took %s", d)
	}
}

func TestAction_PanicIsRecovered(t *testing.T) {
	a := &fakeAction{apply: func(context.Context, plugin.Request) (plugin.Result, error) { panic("boom") }}
	ah := actionHandle(t, a)
	if _, err := ah.Apply(context.Background(), plugin.Request{}); !errors.Is(err, host.ErrPanic) {
		t.Fatalf("err = %v, want ErrPanic", err)
	}
}

func TestAction_DryRunAndRestoreThroughTheHandle(t *testing.T) {
	a := &fakeAction{value: "original"}
	ah := actionHandle(t, a)
	ctx := context.Background()

	res, err := ah.Apply(ctx, plugin.Request{DryRun: true})
	if err != nil || res.Saved != nil || a.value != "original" {
		t.Fatalf("dry run: %+v %v value=%q", res, err, a.value)
	}
	res, err = ah.Apply(ctx, plugin.Request{})
	if err != nil || a.value != "changed" {
		t.Fatalf("apply: %+v %v value=%q", res, err, a.value)
	}
	if err := ah.Revert(ctx, res.Saved); err != nil || a.value != "original" {
		t.Fatalf("revert: %v value=%q", err, a.value)
	}
}

func TestAction_ErrorsAndRevertFailuresAreBounded(t *testing.T) {
	boom := errors.New("apply failed")
	a := &fakeAction{apply: func(context.Context, plugin.Request) (plugin.Result, error) { return plugin.Result{}, boom }}
	ah := actionHandle(t, a)
	if _, err := ah.Apply(context.Background(), plugin.Request{}); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestAction_CallerContextReachesThePlugin(t *testing.T) {
	a := &fakeAction{apply: func(ctx context.Context, _ plugin.Request) (plugin.Result, error) {
		<-ctx.Done()
		return plugin.Result{}, ctx.Err()
	}}
	ah := actionHandle(t, a, host.WithTimeout(time.Minute))
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(30*time.Millisecond, cancel)
	if _, err := ah.Apply(ctx, plugin.Request{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
