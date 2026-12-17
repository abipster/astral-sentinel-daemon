// Package prometheus is a built-in output that serves the daemon's readings,
// level, mode, source availability and counters on /metrics in the
// Prometheus text format. The format is written by hand: the plugin adds no
// dependency.
package prometheus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// Name is the registered name of the output.
const Name = "prometheus"

// DefaultListen is where the plugin listens when `listen` is not set. It is
// loopback only: exposing the metrics is an explicit choice.
const DefaultListen = "127.0.0.1:9101"

// eventRecovery is the kind of event the daemon sends when the level drops
// back. The host's event kinds do not name it yet, so it is spelled here.
const eventRecovery plugin.EventKind = "recovery"

// closeTimeout bounds how long Close waits for open scrapes.
const closeTimeout = 2 * time.Second

func init() { plugin.RegisterOutput(Name, New) }

// options holds the YAML options of the output.
type options struct {
	Listen string `yaml:"listen"`
	// MinLevel is read by the notify rules, never by this output: samples
	// are not filtered.
	MinLevel any `yaml:"min_level"`
}

// Output serves the metrics. It implements plugin.Output, plugin.Starter,
// plugin.HealthChecker and plugin.SampleSink.
type Output struct {
	addr string
	log  *slog.Logger

	mu sync.Mutex // guards st; held only to swap or copy small values
	st state

	srvMu   sync.Mutex // guards the fields below
	ln      net.Listener
	srv     *http.Server
	closed  bool
	serveEr error
}

// New builds the output from its YAML options.
func New(cfg plugin.OutputConfig, env plugin.Env) (plugin.Output, error) {
	var o options
	if err := plugin.DecodeOptions(cfg.Raw, &o); err != nil {
		return nil, fmt.Errorf("prometheus: %w", err)
	}
	addr := DefaultListen
	if o.Listen != "" {
		addr = o.Listen
	}
	log := env.Logger
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if err := checkListen(addr); err != nil {
		return nil, fmt.Errorf("prometheus: invalid listen: %w", err)
	}
	if exposed(addr) {
		log.Warn("prometheus listens on every interface and has no authentication", "listen", addr)
	}
	return &Output{addr: addr, log: log, st: state{events: map[string]uint64{}}}, nil
}

// checkListen requires host:port with a port from 1 to 65535.
func checkListen(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("must be host:port")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return errors.New("the port must be a number from 1 to 65535")
	}
	return nil
}

// exposed reports whether addr listens on every interface: an empty host or
// an unspecified address such as 0.0.0.0 or ::.
func exposed(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsUnspecified()
}

// Name returns the registered name.
func (*Output) Name() string { return Name }

// Observe stores the snapshot for the next scrape. It never blocks on a
// scraper: it only swaps what the next scrape renders.
func (o *Output) Observe(s plugin.Snapshot) {
	o.mu.Lock()
	o.st.snap = &s
	o.setLevel(s.At, s.Level, s.LevelName)
	o.mu.Unlock()
}

// setLevel takes the level unless it is older than the one already held, so a
// queued event never overwrites newer state. The caller holds o.mu.
func (o *Output) setLevel(at time.Time, level int, name string) {
	if o.st.haveLevel && at.Before(o.st.levelAt) {
		return
	}
	o.st.level, o.st.levelName, o.st.levelAt, o.st.haveLevel = level, name, at, true
}

// Handle counts the event by kind and follows the level.
func (o *Output) Handle(_ context.Context, ev plugin.Event) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.st.events[string(ev.Kind)]++
	if ev.Kind == plugin.EventLevelChange || ev.Kind == eventRecovery {
		o.setLevel(ev.At, ev.Level, ev.LevelName)
	}
	return nil
}

// current returns a consistent copy of the state to render.
func (o *Output) current() state {
	o.mu.Lock()
	defer o.mu.Unlock()
	st := o.st
	st.events = make(map[string]uint64, len(o.st.events))
	for k, v := range o.st.events {
		st.events[k] = v
	}
	return st
}
