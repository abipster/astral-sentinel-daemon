package hostpoweroff_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
	"github.com/abipster/astral-sentinel-daemon/plugins/actions/hostpoweroff"
)

// fakeRunner records calls and never runs anything.
type fakeRunner struct {
	calls      []string
	syncErr    error
	powerErr   error
	blockSync  bool
	syncWasCut time.Duration
}

func (f *fakeRunner) Run(ctx context.Context, name string, args ...string) error {
	f.calls = append(f.calls, strings.Join(append([]string{name}, args...), " "))
	if name == "sync" {
		if f.blockSync {
			start := time.Now()
			<-ctx.Done()
			f.syncWasCut = time.Since(start)
			return ctx.Err()
		}
		return f.syncErr
	}
	return f.powerErr
}

const poweroff = "systemctl --no-block poweroff"

func apply(t *testing.T, f *fakeRunner, opts hostpoweroff.Options, dry bool) (plugin.Result, error) {
	t.Helper()
	return hostpoweroff.New(opts, f).Apply(context.Background(), plugin.Request{DryRun: dry})
}

func equal(a, b []string) bool { return strings.Join(a, "|") == strings.Join(b, "|") }

func TestApply_DryRunNeverExecutes(t *testing.T) {
	f := &fakeRunner{}
	res, err := apply(t, f, hostpoweroff.Options{}, true)
	if err != nil || len(f.calls) != 0 || res.Saved != nil {
		t.Fatalf("calls=%v saved=%v err=%v", f.calls, res.Saved, err)
	}
	if !strings.Contains(res.Summary, "dry-run") || !strings.Contains(res.Summary, "poweroff") {
		t.Errorf("summary = %q", res.Summary)
	}
}

func TestApply_ArmedRunsSyncThenPoweroff(t *testing.T) {
	f := &fakeRunner{}
	res, err := apply(t, f, hostpoweroff.Options{}, false)
	if err != nil || !equal(f.calls, []string{"sync", poweroff}) || res.Saved != nil {
		t.Fatalf("calls=%v err=%v", f.calls, err)
	}
	if res.Summary != "sync ok, poweroff queued" {
		t.Errorf("summary = %q", res.Summary)
	}
}

func TestApply_FailingSyncStillPowersOff(t *testing.T) {
	f := &fakeRunner{syncErr: errors.New("io error")}
	res, err := apply(t, f, hostpoweroff.Options{}, false)
	if err != nil || !equal(f.calls, []string{"sync", poweroff}) {
		t.Fatalf("calls=%v err=%v", f.calls, err)
	}
	if !strings.Contains(res.Summary, "sync failed: io error") {
		t.Errorf("summary = %q", res.Summary)
	}
}

func TestApply_SyncTimesOut(t *testing.T) {
	f := &fakeRunner{blockSync: true}
	res, err := apply(t, f, hostpoweroff.Options{SyncTimeout: 50 * time.Millisecond}, false)
	if err != nil || !equal(f.calls, []string{"sync", poweroff}) {
		t.Fatalf("calls=%v err=%v", f.calls, err)
	}
	if f.syncWasCut < 40*time.Millisecond || f.syncWasCut > 2*time.Second {
		t.Errorf("sync canceled after %v", f.syncWasCut)
	}
	if !strings.Contains(res.Summary, "sync failed") {
		t.Errorf("summary = %q", res.Summary)
	}
}

func TestApply_PoweroffFailureIsAnError(t *testing.T) {
	cause := errors.New("no systemd")
	f := &fakeRunner{powerErr: cause}
	res, err := apply(t, f, hostpoweroff.Options{}, false)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "host_poweroff: poweroff:") {
		t.Fatalf("err = %v", err)
	}
	if f.calls[0] != "sync" || res.Summary == "" {
		t.Errorf("calls=%v summary=%q", f.calls, res.Summary)
	}
}

func TestApply_BothFail(t *testing.T) {
	syncCause, powerCause := errors.New("sync boom"), errors.New("power boom")
	f := &fakeRunner{syncErr: syncCause, powerErr: powerCause}
	res, err := apply(t, f, hostpoweroff.Options{}, false)
	if !errors.Is(err, syncCause) || !errors.Is(err, powerCause) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(res.Summary, "sync failed") || !strings.Contains(res.Summary, "poweroff failed") {
		t.Errorf("summary = %q", res.Summary)
	}
}

func TestApply_CanceledContext(t *testing.T) {
	f := &fakeRunner{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := hostpoweroff.New(hostpoweroff.Options{}, f).Apply(ctx, plugin.Request{})
	if !errors.Is(err, context.Canceled) || len(f.calls) != 0 {
		t.Fatalf("err=%v calls=%v", err, f.calls)
	}
}

func TestRevertAndClose_AreNoOps(t *testing.T) {
	f := &fakeRunner{}
	a := hostpoweroff.New(hostpoweroff.Options{}, f)
	if a.Name() != "host_poweroff" {
		t.Errorf("name = %q", a.Name())
	}
	for _, s := range []plugin.State{nil, plugin.State("x")} {
		if err := a.Revert(context.Background(), s); err != nil {
			t.Errorf("Revert: %v", err)
		}
	}
	if err := a.Close(); err != nil || len(f.calls) != 0 {
		t.Errorf("Close=%v calls=%v", err, f.calls)
	}
}

// Fixed commands: whatever the options, only these two commands run.
func TestApply_CommandsAreFixed(t *testing.T) {
	for _, o := range []hostpoweroff.Options{{}, {SyncTimeout: time.Second}} {
		f := &fakeRunner{}
		if _, err := apply(t, f, o, false); err != nil || !equal(f.calls, []string{"sync", poweroff}) {
			t.Errorf("opts %+v: calls=%v err=%v", o, f.calls, err)
		}
	}
}
