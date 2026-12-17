package executor_test

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/executor"
	"github.com/abipster/astral-sentinel-daemon/internal/core/executor/executortest"
	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// Scenario: Startup sweep.
func TestStartup_SweepRevertsEveryActionWithNil(t *testing.T) {
	h := newHarness(t, ladder())
	h.opt.StartupSweep = true
	release := make(chan struct{})
	h.act("off").RevertFunc = func(context.Context, plugin.State) error {
		<-release // the first sweep call blocks: Start must not wait for it
		return nil
	}
	start := time.Now()
	h.start()
	if took := time.Since(start); took > time.Second {
		t.Fatalf("Start took %v, want it to return at once", took)
	}
	h.level(policy.LevelOK, config.LevelWarn) // handled after the sweep
	close(release)
	h.waitApplied(config.LevelWarn)

	calls := h.log.Calls()
	var sweep []string
	for _, c := range calls[:9] {
		if c.Op != "revert" || c.Saved != nil {
			t.Fatalf("sweep call %+v, want Revert(ctx, nil)", c)
		}
		sweep = append(sweep, c.Action)
	}
	wantOps(t, sweep, []string{"off", "p2", "p1", "l2", "l1", "t2", "t1", "w2", "w1"})
	wantOps(t, h.log.Ops()[9:], []string{"apply:w1", "apply:w2"})
	if n := len(h.rec.Phase(executor.PhaseStartupSweep)); n != 9 {
		t.Errorf("startup_sweep events = %d, want 9", n)
	}
}

// Scenario: Startup sweep, with DryRun true no Revert is called.
func TestStartup_SweepInDryRunCallsNothing(t *testing.T) {
	h := newHarness(t, ladder())
	h.opt.StartupSweep = true
	h.opt.DryRun = true
	h.start()
	h.waitPhase(executor.PhaseStartupSweep, 9)
	if calls := h.log.Calls(); len(calls) != 0 {
		t.Fatalf("calls = %v, want none in dry run", h.log.Ops())
	}
	for _, ev := range h.rec.Phase(executor.PhaseStartupSweep) {
		if ev.Fields[executor.FieldStatus] != "skipped" {
			t.Errorf("event %v, want skipped", ev.Fields)
		}
	}
}

// Scenario: Shutdown reverts in reverse order.
func TestShutdown_RevertsInReverseOrder(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.level(policy.LevelOK, config.LevelPause)
	h.waitApplied(config.LevelPause)
	h.poweroffStart(time.Minute, true, false)

	err := h.ex.Shutdown(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantOps(t, h.opsOf("revert"), []string{"p2", "p1", "l2", "l1", "t2", "t1", "w2", "w1"})
	if got := h.rec.Phase(executor.PhaseCountdownAborted); len(got) != 1 || got[0].Fields[executor.FieldReason] != executor.ReasonShutdown {
		t.Errorf("aborted events = %+v", got)
	}
	h.clock.Advance(2 * time.Minute)
	settle()
	if h.poweroffCalls() != 0 {
		t.Fatal("power-off after shutdown")
	}
	if n := len(h.rec.Phase(executor.PhaseShutdownRevert)); n != 8 {
		t.Errorf("shutdown_revert events = %d, want 8", n)
	}
	if again := h.ex.Shutdown(context.Background()); again != err {
		t.Errorf("second Shutdown = %v, want %v", again, err)
	}
	if st := h.ex.Status(); len(st.Applied) != 0 {
		t.Errorf("applied after shutdown = %+v", st.Applied)
	}
	// Nothing is accepted after Shutdown.
	h.level(policy.LevelOK, config.LevelWarn)
	h.poweroffStart(time.Minute, true, false)
	if err := h.ex.Start(context.Background()); !errors.Is(err, executor.ErrStopped) {
		t.Errorf("Start after Shutdown = %v, want ErrStopped", err)
	}
	if st := h.ex.Status(); st.Countdown.State != executor.CountdownIdle || len(h.opsOf("apply")) != 8 {
		t.Errorf("status after shutdown = %+v", st)
	}
}

// A failed shutdown revert is reported and joined; the others still run.
func TestShutdown_JoinsRevertErrors(t *testing.T) {
	h := newHarness(t, ladder())
	h.act("t1").RevertFunc = func(context.Context, plugin.State) error { return errors.New("t1 stuck") }
	h.start()
	h.level(policy.LevelOK, config.LevelThrottle)
	h.waitApplied(config.LevelThrottle)
	err := h.ex.Shutdown(context.Background())
	if err == nil || !strings.Contains(err.Error(), "t1 stuck") {
		t.Fatalf("Shutdown = %v, want the t1 error", err)
	}
	wantOps(t, h.opsOf("revert"), []string{"t2", "t1", "w2", "w1"})
}

// RevertOnShutdown false and dry run revert nothing.
func TestShutdown_NoRevertWhenOffOrDryRun(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*executor.Options)
	}{
		{"RevertOnShutdown false", func(o *executor.Options) { o.RevertOnShutdown = false }},
		{"dry run", func(o *executor.Options) { o.DryRun = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, ladder())
			tc.set(&h.opt)
			h.start()
			h.level(policy.LevelOK, config.LevelWarn)
			h.waitApplied(config.LevelWarn)
			if err := h.ex.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			if n := len(h.opsOf("revert")); n != 0 {
				t.Errorf("reverts = %d, want 0", n)
			}
		})
	}
}

// Scenario: Shutdown after a real power-off reverts nothing.
func TestShutdown_AfterRealPoweroffRevertsNothing(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	h.level(policy.LevelOK, config.LevelPause)
	h.waitApplied(config.LevelPause)
	h.poweroffStart(time.Minute, true, false)
	h.expire(time.Minute)
	h.waitStatus("power-off issued", func(s executor.Status) bool { return s.PoweroffIssued })
	if err := h.ex.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(h.opsOf("revert")); n != 0 {
		t.Errorf("reverts = %d, want 0 after a real power-off", n)
	}
}

// Shutdown waits for a power-off that is running.
func TestShutdown_WaitsForFiring(t *testing.T) {
	h := newHarness(t, ladder())
	entered, release := make(chan struct{}), make(chan struct{})
	h.act("off").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		close(entered)
		<-release
		return plugin.Result{}, nil
	}
	h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	h.waitApplied(config.LevelWarn)
	h.poweroffStart(time.Minute, true, false)
	h.expire(time.Minute)
	<-entered

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := h.ex.Shutdown(ctx); err == nil {
		t.Fatal("Shutdown did not report the running power-off")
	}
	close(release)
	if n := len(h.opsOf("revert")); n != 0 {
		t.Errorf("reverts = %d while powering off", n)
	}
}

// Scenario: Shutdown is bounded.
func TestShutdown_IsBounded(t *testing.T) {
	h := newHarness(t, ladder())
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.act("w2").RevertFunc = func(context.Context, plugin.State) error {
		<-release // ignores ctx
		return nil
	}
	h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	h.waitApplied(config.LevelWarn)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := h.ex.Shutdown(ctx)
	if took := time.Since(start); took > time.Second {
		t.Fatalf("Shutdown took %v", took)
	}
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "w2") {
		t.Fatalf("Shutdown = %v, want the w2 deadline error", err)
	}
	for _, ev := range h.rec.Phase(executor.PhaseShutdownRevert) {
		if ev.Fields[executor.FieldStatus] != "timeout" {
			t.Errorf("event %v, want timeout", ev.Fields)
		}
	}
}

// Shutdown does not wait past ctx for a ladder call in flight.
func TestShutdown_BoundedByInFlightCall(t *testing.T) {
	h := newHarness(t, ladder())
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.act("w1").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		close(entered)
		<-release
		return plugin.Result{}, nil
	}
	h.start()
	h.level(policy.LevelOK, config.LevelWarn)
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := h.ex.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown = %v, want a deadline error", err)
	}
}

// Shutdown before Start does nothing.
func TestShutdown_BeforeStart(t *testing.T) {
	h := newHarness(t, ladder())
	ex, err := executor.New(h.cfg, h.deps(), h.opt)
	if err != nil {
		t.Fatal(err)
	}
	if err := ex.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStart_TwiceIsANoOp(t *testing.T) {
	h := newHarness(t, ladder())
	h.start()
	if err := h.ex.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestNew_Validates(t *testing.T) {
	h := newHarness(t, ladder())
	tests := []struct {
		name string
		cfg  *config.Config
		dep  func(*executor.Deps)
		opt  func(*executor.Options)
		bad  bool // ErrBadOptions
	}{
		{name: "nil config", cfg: nil},
		{name: "invalid config", cfg: &config.Config{Version: 99}},
		{name: "no Actions", dep: func(d *executor.Deps) { d.Actions = nil }, bad: true},
		{name: "no Live", dep: func(d *executor.Deps) { d.Live = nil }, bad: true},
		{name: "no Emit", dep: func(d *executor.Deps) { d.Emit = nil }, bad: true},
		{name: "no CancelEngine", dep: func(d *executor.Deps) { d.CancelEngine = nil }, bad: true},
		{name: "no EndCountdown", dep: func(d *executor.Deps) { d.EndCountdown = nil }, bad: true},
		{name: "zero timeout", opt: func(o *executor.Options) { o.FinalCheckTimeout = 0 }, bad: true},
		{name: "negative max age", opt: func(o *executor.Options) { o.FinalCheckMaxAge = -time.Second }, bad: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(9.5)
			if tc.cfg != nil || tc.name == "nil config" {
				cfg = tc.cfg
			}
			d, opt := h.deps(), executor.DefaultOptions()
			if tc.dep != nil {
				tc.dep(&d)
			}
			if tc.opt != nil {
				tc.opt(&opt)
			}
			_, err := executor.New(cfg, d, opt)
			if err == nil {
				t.Fatal("New accepted it")
			}
			if errors.Is(err, executor.ErrBadOptions) != tc.bad {
				t.Errorf("err = %v, ErrBadOptions want %t", err, tc.bad)
			}
		})
	}
}

// Nil Clock and Logger mean the real clock and the default logger.
func TestNew_DefaultsClockAndLogger(t *testing.T) {
	h := newHarness(t, ladder())
	d := h.deps()
	d.Clock, d.Logger = nil, nil
	d.Live = executortest.LiveFunc(func(context.Context) (policy.Readings, error) {
		return executortest.PinReadings(12.5, time.Now()), nil
	})
	ex, err := executor.New(h.cfg, d, h.opt)
	if err != nil {
		t.Fatal(err)
	}
	ex.Submit(policy.PoweroffStart{At: time.Now(), Countdown: time.Hour, Armed: false})
	if err := ex.Cancel(time.Now()); err != nil {
		t.Fatal(err)
	}
	ex.Submit(policy.PoweroffStart{At: time.Now().Add(-time.Hour), Countdown: time.Millisecond})
	if !h.log.WaitCalls(1, wait) {
		t.Fatal("the real clock did not fire")
	}
}

// fakeSource and fakeAction let the test build a real host.
type fakeSource struct{}

func (fakeSource) Name() string                                { return "exectest_source" }
func (fakeSource) Read(context.Context) (plugin.Sample, error) { return plugin.Sample{}, nil }
func (fakeSource) Close() error                                { return nil }

type fakeAction struct{}

func (fakeAction) Name() string { return "exectest_action" }
func (fakeAction) Apply(_ context.Context, req plugin.Request) (plugin.Result, error) {
	return plugin.Result{Summary: req.LevelName}, nil
}
func (fakeAction) Revert(context.Context, plugin.State) error { return nil }
func (fakeAction) Close() error                               { return nil }

func init() {
	plugin.RegisterSource("exectest_source", func(plugin.SourceConfig) (plugin.Source, error) { return fakeSource{}, nil })
	plugin.RegisterAction("exectest_action", func(plugin.ActionConfig, plugin.Env) (plugin.Action, error) { return fakeAction{}, nil })
}

func TestFromHost_ReturnsTheHostsActionsInOrder(t *testing.T) {
	cfg := testConfig(9.5)
	cfg.Sources = []config.RawBlock{{Type: "exectest_source"}}
	block := config.RawBlock{Type: "exectest_action", Raw: []byte("type: exectest_action\n")}
	cfg.Levels = config.Levels{{Name: config.LevelThrottle, Actions: []config.RawBlock{block, block}}}
	hst, err := host.New(cfg, plugin.Env{Lookup: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hst.Stop(context.Background()) })
	src := executor.FromHost(hst)
	acts := src(config.LevelThrottle)
	if len(acts) != 2 || acts[0].Name() != "exectest_action" {
		t.Fatalf("actions = %v", acts)
	}
	if res, err := acts[0].Apply(context.Background(), plugin.Request{LevelName: "throttle"}); err != nil || res.Summary != "throttle" {
		t.Errorf("Apply = %+v, %v", res, err)
	}
	if len(src(config.LevelWarn)) != 0 {
		t.Error("warn has actions")
	}
}

// Scenario: Core stays OS-neutral (Rule 8): the package imports only these.
// The GOOS=windows build and the no-plugins check of internal/core/... are
// in pkg/plugin's portability tests.
func TestPurity_ImportsNoOSPackage(t *testing.T) {
	allowed := map[string]bool{
		"context": true, "errors": true, "fmt": true, "log/slog": true, "strconv": true,
		"slices": true, "sync": true, "time": true,
		"github.com/abipster/astral-sentinel-daemon/internal/core/config": true,
		"github.com/abipster/astral-sentinel-daemon/internal/core/host":   true,
		"github.com/abipster/astral-sentinel-daemon/internal/core/policy": true,
		"github.com/abipster/astral-sentinel-daemon/pkg/plugin":           true,
	}
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			if path, _ := strconv.Unquote(imp.Path.Value); !allowed[path] {
				t.Errorf("%s imports %q", p, path)
			}
		}
	}
}

// Scenario: no hostname, ID, address or token appears in code or tests
// (Rule 9).
func TestPurity_NoSetupSpecificValues(t *testing.T) {
	ipv4 := regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
	pci := regexp.MustCompile(`\b[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]\b`)
	paths, _ := filepath.Glob("*.go")
	more, _ := filepath.Glob("executortest/*.go")
	for _, p := range append(paths, more...) {
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if m := ipv4.Find(src); m != nil {
			t.Errorf("%s holds an address %s", p, m)
		}
		if m := pci.Find(src); m != nil {
			t.Errorf("%s holds a PCI address %s", p, m)
		}
	}
}

// Scenario: no event text, Status or error contains a secret value (Rule 7).
// The executor never reads secrets; a secret in the config's environment
// does not reach its output.
func TestSecrets_NeverInEventsStatusOrErrors(t *testing.T) {
	const secret = "exectest-secret-value-123"
	t.Setenv("EXECTEST_TOKEN", secret)
	h := newHarness(t, ladder())
	h.cfg.Outputs = []config.RawBlock{{Type: "telegram", Raw: []byte("type: telegram\ntoken_env: EXECTEST_TOKEN\n")}}
	long := strings.Repeat("x", 300)
	h.act("w1").ApplyFunc = func(context.Context, plugin.Request) (plugin.Result, error) {
		return plugin.Result{}, errors.New(long)
	}
	h.start()
	h.level(policy.LevelOK, config.LevelPause)
	h.waitApplied(config.LevelPause)
	h.poweroffStart(time.Minute, false, false)
	h.expire(time.Minute)
	h.waitPhase(executor.PhasePoweroff, 2)
	err := h.ex.Shutdown(context.Background())

	text := fmt.Sprintf("%+v %+v %v", h.rec.Events(), h.ex.Status(), err)
	if strings.Contains(text, secret) {
		t.Fatal("a secret reached the executor's output")
	}
	for _, ev := range h.rec.Phase(executor.PhaseApply) {
		if e := ev.Fields[executor.FieldError]; e != "" && len(e) != 200 {
			t.Errorf("error field is %d characters, want it cut to 200", len(e))
		}
	}
}
