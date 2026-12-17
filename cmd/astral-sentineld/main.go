// Command astral-sentineld is the Astral Sentinel daemon.
//
//	astral-sentineld run [--config <file>] [--control-socket <path>]
//	                                         build the plugins and run
//	astral-sentineld check <file>            validate a config file
//	astral-sentineld -version                print the version
//
// Built-in plugins are linked by one tiny file per plugin,
// plugin_<name>.go, that holds only the package clause and the blank import
// of the plugin's package. A plugin ticket adds its own file and never edits
// this one.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"syscall"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/api"
	"github.com/abipster/astral-sentinel-daemon/internal/core/availability"
	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/dispatch"
	"github.com/abipster/astral-sentinel-daemon/internal/core/executor"
	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/internal/core/journal"
	"github.com/abipster/astral-sentinel-daemon/internal/core/loop"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/internal/platform/sdnotify"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// defaultConfigPath is where the systemd unit's package installs the config.
const defaultConfigPath = "/etc/astral-sentinel/astral-sentinel.yaml"

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, lookup config.LookupFunc, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("astral-sentineld", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: astral-sentineld [-version]")
		_, _ = fmt.Fprintln(stderr, "       astral-sentineld run [--config <file>] [--control-socket <path>]")
		_, _ = fmt.Fprintln(stderr, "       astral-sentineld check <file>")
		fs.PrintDefaults()
	}
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if *showVersion {
		_, _ = fmt.Fprintf(stdout, "astral-sentineld %s\n", buildVersion())
		return 0
	}

	rest := fs.Args()
	if len(rest) == 0 {
		fs.Usage()
		return 2
	}
	switch rest[0] {
	case "check":
		if len(rest) != 2 {
			_, _ = fmt.Fprintln(stderr, "astral-sentineld: usage: astral-sentineld check <file>")
			return 2
		}
		return config.Check(rest[1], lookup, stdout, stderr)
	case "run":
		return runDaemon(ctx, rest[1:], lookup, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "astral-sentineld: unknown command %q\n", rest[0])
		return 2
	}
}

// runDaemon is the run command: it loads the config, builds the daemon,
// runs the sampling loop until SIGINT, SIGTERM or the end of ctx, then stops
// everything in order.
func runDaemon(ctx context.Context, args []string, lookup config.LookupFunc, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("astral-sentineld run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", defaultConfigPath, "path of the config file")
	socket := fs.String("control-socket", api.DefaultSocketPath, "path of the control API socket")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "astral-sentineld: usage: astral-sentineld run [--config <file>] [--control-socket <path>]")
		return 2
	}

	cfg, err := loadConfig(*path, lookup)
	if err != nil {
		reportConfigErrors(stderr, *path, err)
		return 1
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	watchdog, _ := sdnotify.WatchdogInterval() // 0, so off, outside systemd
	d, err := buildDaemon(cfg, lookup, daemonDeps{
		clock: realClock{}, notifier: sdnotify.Default{}, watchdog: watchdog,
		socketPath: *socket, log: log, journal: stderr,
	})
	if err != nil {
		reportConfigErrors(stderr, *path, err)
		return 1
	}

	// Register for the signals before anything starts, so none is missed.
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()

	code := 0
	err = d.run(ctx, func() { _, _ = fmt.Fprintln(stdout, "astral-sentineld: running") })
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "astral-sentineld: %v\n", err)
		code = 1
	}
	_, _ = fmt.Fprintln(stdout, "astral-sentineld: stopped")
	return code
}

// daemonDeps are what the daemon takes from its surroundings. Tests replace
// the clock, the notifier and the socket.
type daemonDeps struct {
	clock    daemonClock
	notifier loop.Notifier
	// watchdog is how often to send WATCHDOG=1; 0 sends none.
	watchdog   time.Duration
	socketPath string
	log        *slog.Logger
	// journal receives the journal lines.
	journal io.Writer
}

// daemonClock drives both the loop and the executor.
type daemonClock interface {
	loop.Clock
	executor.Clock
}

// daemon is every built part of the running daemon.
type daemon struct {
	host    *host.Host
	exe     *executor.Executor
	loop    *loop.Loop
	api     *api.Server
	journal *journal.Journal
	log     *slog.Logger

	apiStop context.CancelFunc
	apiDone chan struct{}
}

// buildDaemon builds the plugin host, the availability tracker, the policy
// engine, the dispatcher, the journal, the executor, the loop and the
// control API. Nothing starts.
func buildDaemon(cfg *config.Config, lookup config.LookupFunc, deps daemonDeps) (*daemon, error) {
	h, err := host.New(cfg, plugin.Env{Lookup: lookup, Logger: deps.log})
	if err != nil {
		return nil, err
	}
	srcs := h.Sources()
	names := make([]string, len(srcs))
	for i, s := range srcs {
		names[i] = s.Name()
	}
	tracker, err := availability.New(names, availability.Options{})
	if err != nil {
		return nil, err
	}
	eng, err := policy.New(cfg, policy.DefaultOptions())
	if err != nil {
		return nil, err
	}
	dsp, err := dispatch.New(dispatch.NewHostSink(h, cfg), dispatch.Options{})
	if err != nil {
		return nil, err
	}
	jr := journal.New(cfg, deps.journal)

	// The executor and the loop need each other: the executor's final check
	// and engine calls go through the loop, which owns the engine. ref is
	// set right after the loop is built, before anything runs.
	ref := &loopRef{}
	exe, err := executor.New(cfg, executor.Deps{
		Actions:      executor.FromHost(h),
		Live:         ref,
		Emit:         actionEmitter{host: h, journal: jr},
		CancelEngine: ref.cancelEngine,
		EndCountdown: ref.endCountdown,
		Clock:        deps.clock,
		Logger:       deps.log,
	}, executor.DefaultOptions())
	if err != nil {
		_ = jr.Close(context.Background())
		return nil, err
	}

	store := &api.Store{}
	srv, err := api.New(store, canceler{exe: exe, clock: deps.clock, log: deps.log},
		api.Options{SocketPath: deps.socketPath, Now: deps.clock.Now})
	if err != nil {
		_ = jr.Close(context.Background())
		return nil, err
	}
	d := &daemon{host: h, exe: exe, api: srv, journal: jr, log: deps.log}
	lp, err := loop.New(srcs, tracker, eng, dsp, exe, loop.Options{
		Interval:         cfg.Settings.SampleInterval,
		Clock:            deps.clock,
		Notifier:         deps.notifier,
		WatchdogInterval: deps.watchdog,
		Journal:          jr,
		Observer:         &snapshotter{host: h, sinks: h.SampleSinks(), store: store},
		Teardown:         []loop.Teardown{d.stopAPI, h.Stop, jr.Close},
		Logger:           deps.log,
	})
	if err != nil {
		_ = jr.Close(context.Background())
		return nil, err
	}
	ref.l, d.loop = lp, lp
	return d, nil
}

// run starts the host, the executor (its startup sweep restores what a
// previous run left) and the control API, then runs the loop until ctx is
// done. The loop's shutdown stops the executor, the API, the host and the
// journal, in that order. started is called once everything runs. If the
// host or the executor cannot start, run stops what started and closes the
// journal before it returns the error.
func (d *daemon) run(ctx context.Context, started func()) error {
	if err := d.host.Start(ctx); err != nil {
		// A host that failed may have started some plugins: stop it too.
		return d.abortStart(err, d.host.Stop)
	}
	if err := d.exe.Start(ctx); err != nil {
		return d.abortStart(err, d.host.Stop)
	}
	apiCtx, stopAPI := context.WithCancel(context.Background())
	d.apiStop, d.apiDone = stopAPI, make(chan struct{})
	go func() {
		defer close(d.apiDone)
		// A control API that cannot serve must not stop the protection.
		if err := d.api.Serve(apiCtx); err != nil {
			d.log.Error("control API stopped", "error", err)
		}
	}()
	started()
	return d.loop.Run(ctx)
}

// abortStart runs stops, in the order given (the reverse of the start
// order), then closes the journal, all within loop.DefaultStopTimeout. It
// returns err joined with their errors.
func (d *daemon) abortStart(err error, stops ...loop.Teardown) error {
	ctx, cancel := context.WithTimeout(context.Background(), loop.DefaultStopTimeout)
	defer cancel()
	errs := []error{err}
	for _, stop := range append(stops, d.journal.Close) {
		if e := stop(ctx); e != nil {
			errs = append(errs, e)
		}
	}
	return errors.Join(errs...)
}

// stopAPI stops the control API server and waits for it, at most until ctx
// is done.
func (d *daemon) stopAPI(ctx context.Context) error {
	if d.apiStop == nil {
		return nil
	}
	d.apiStop()
	select {
	case <-d.apiDone:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("control API: %w", ctx.Err())
	}
}

// loopRef lets the executor reach the loop that is built after it.
type loopRef struct{ l *loop.Loop }

// ReadLive implements executor.LiveReader.
func (r *loopRef) ReadLive(ctx context.Context) (policy.Readings, error) { return r.l.ReadLive(ctx) }

func (r *loopRef) cancelEngine(now time.Time) error { return r.l.CancelEngine(now) }

func (r *loopRef) endCountdown(now time.Time, reason string) error {
	return r.l.EndCountdown(now, reason)
}

// actionEmitter sends the executor's action results to every output and
// journals the failed action calls. It never blocks.
type actionEmitter struct {
	host    *host.Host
	journal *journal.Journal
}

// Emit implements executor.Emitter.
func (e actionEmitter) Emit(ev plugin.Event) {
	e.host.Emit(ev)
	if f, ok := actionFailure(ev); ok {
		e.journal.ActionFailed(f)
	}
}

// actionFailure turns a failed action call into a journal line.
func actionFailure(ev plugin.Event) (journal.ActionFailed, bool) {
	action := ev.Fields[executor.FieldAction]
	status := executor.Outcome(ev.Fields[executor.FieldStatus])
	if action == "" || status == executor.OutcomeOK || status == executor.OutcomeSkipped {
		return journal.ActionFailed{}, false
	}
	phase := "apply"
	switch executor.Phase(ev.Fields[executor.FieldPhase]) {
	case executor.PhaseRevert, executor.PhaseShutdownRevert, executor.PhaseStartupSweep:
		phase = "revert"
	}
	kind := "other"
	if status == executor.OutcomeTimeout || status == executor.OutcomePanic {
		kind = string(status)
	}
	return journal.ActionFailed{
		At: ev.At, Level: config.LevelName(ev.LevelName), Action: action, Phase: phase, Kind: kind,
	}, true
}

// canceler is the control API's cancel: API, then executor, then engine.
type canceler struct {
	exe   *executor.Executor
	clock daemonClock
	log   *slog.Logger
}

// CancelPoweroff implements api.Canceler.
func (c canceler) CancelPoweroff(_ context.Context, reason string) (api.CancelResult, error) {
	err := c.exe.Cancel(c.clock.Now())
	switch {
	case err == nil:
		c.log.Info("power-off countdown cancelled", "by", reason)
		return api.Cancelled, nil
	case errors.Is(err, executor.ErrNoCountdown):
		return api.NoCountdown, nil
	default:
		return "", err
	}
}

// pluginRefresh is how often the snapshot re-reads the plugin counters:
// host.Status asks every plugin for its health.
const pluginRefresh = time.Second

// snapshotter turns each loop observation into a plugin.Snapshot for every
// SampleSink output and an api.Status for the control API. It runs on the
// loop's observer goroutine.
type snapshotter struct {
	host  *host.Host
	sinks []plugin.SampleSink
	store *api.Store

	pluginsAt time.Time
	plugins   []plugin.PluginCounters
}

// Observe implements loop.Observer.
func (s *snapshotter) Observe(o loop.Observation) {
	s.refreshPlugins(o.At)
	for _, sink := range s.sinks {
		s.observeSink(sink, o)
	}
	s.store.Set(apiStatus(o))
}

// observeSink gives one sink its own snapshot. A panic is the sink's
// problem, not the loop's.
func (s *snapshotter) observeSink(sink plugin.SampleSink, o loop.Observation) {
	defer func() {
		if recover() != nil {
			slog.Error("a sample sink panicked")
		}
	}()
	snap := snapshot(o)
	snap.Plugins = slices.Clone(s.plugins)
	sink.Observe(snap)
}

func (s *snapshotter) refreshPlugins(now time.Time) {
	if s.plugins != nil && now.Sub(s.pluginsAt) < pluginRefresh {
		return
	}
	s.pluginsAt = now
	s.plugins = s.plugins[:0]
	for _, p := range s.host.Status() {
		s.plugins = append(s.plugins, plugin.PluginCounters{
			Kind: p.Kind, Type: p.Type, Panics: p.Panics, Timeouts: p.Timeouts, Dropped: p.Dropped,
		})
	}
}

// snapshot builds the plugin.Snapshot of an observation, with fresh maps.
func snapshot(o loop.Observation) plugin.Snapshot {
	stats := map[string]loop.SourceStats{}
	for _, s := range o.Stats.Sources {
		stats[s.Name] = s
	}
	snap := plugin.Snapshot{
		At: o.At, Level: o.Engine.Level.Rank(), LevelName: string(o.Engine.Level),
		Mode: string(o.Availability.Mode), Values: values(o.Readings),
		Loop: plugin.LoopStats{
			Ticks: o.Stats.Ticks, Overruns: o.Stats.Overruns, DroppedEvents: o.Stats.DroppedEvents,
			Last: o.Stats.Last, Max: o.Stats.Max, Sum: o.Stats.Sum,
		},
	}
	for _, src := range o.Availability.Sources {
		st := stats[src.Name]
		snap.Sources = append(snap.Sources, plugin.SourceState{
			Name: src.Name, State: string(src.State), Reason: string(src.Reason), Degraded: src.Degraded,
			Errors: st.Errors, Timeouts: st.Timeouts,
		})
	}
	return snap
}

// apiStatus builds the control API's status of an observation. Its sources
// are in config order, the order of the loop's stats.
func apiStatus(o loop.Observation) api.Status {
	byName := map[string]availability.SourceStatus{}
	for _, s := range o.Availability.Sources {
		byName[s.Name] = s
	}
	st := api.Status{
		At: o.At, Level: o.Engine.Level.Rank(), LevelName: string(o.Engine.Level),
		Mode: string(o.Availability.Mode), Latched: o.Engine.Latched, Values: values(o.Readings),
	}
	for _, s := range o.Stats.Sources {
		a := byName[s.Name]
		st.Sources = append(st.Sources, api.SourceStatus{Name: s.Name, State: string(a.State), Reason: string(a.Reason)})
	}
	if c := o.Engine.Countdown; c != nil {
		st.Countdown = &api.Countdown{
			Deadline: c.Start.Add(c.Duration), Total: c.Duration, HardTrip: c.HardTrip, Armed: c.Armed,
			Rule: fmt.Sprintf("rules[%d]", c.Rule.Index),
		}
	}
	return st
}

func values(r policy.Readings) map[string]float64 {
	out := make(map[string]float64, len(r))
	for name, rd := range r {
		out[name] = rd.Value
	}
	return out
}

// realClock is the wall clock, for the loop and the executor.
type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) NewTicker(d time.Duration) loop.Ticker { return realTicker{time.NewTicker(d)} }

func (realClock) NewTimer(d time.Duration) executor.Timer { return realTimer{time.NewTimer(d)} }

type realTicker struct{ t *time.Ticker }

func (r realTicker) C() <-chan time.Time { return r.t.C }
func (r realTicker) Stop()               { r.t.Stop() }

type realTimer struct{ t *time.Timer }

func (r realTimer) C() <-chan time.Time { return r.t.C }
func (r realTimer) Stop() bool          { return r.t.Stop() }

// loadConfig reads the file, validates it and checks its secrets.
func loadConfig(path string, lookup config.LookupFunc) (*config.Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	cfg, err := config.Parse(f)
	if err != nil {
		return nil, err
	}
	if err := config.CheckSecrets(cfg, lookup); err != nil {
		return nil, err
	}
	return cfg, nil
}

// reportConfigErrors prints one line per problem, each with its field path.
func reportConfigErrors(w io.Writer, path string, err error) {
	var list config.Errors
	if !errors.As(err, &list) {
		_, _ = fmt.Fprintf(w, "%v\n", err)
		return
	}
	for _, e := range list {
		_, _ = fmt.Fprintf(w, "%s: %v\n", path, e)
	}
}

// buildVersion returns the module version that the go command stamped into
// the binary from git: a tag, or a pseudo-version for untagged commits.
func buildVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		return bi.Main.Version
	}
	return "unknown"
}
