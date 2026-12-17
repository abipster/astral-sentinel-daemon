// Package uptimekuma is a built-in output that pushes heartbeats to an Uptime
// Kuma push monitor. The daemon sends "up" every interval while it is healthy
// and "down" at once when a problem starts, and "up" when it ends. Kuma owns
// the alerting: when the daemon or its loop dies, the pushes stop and Kuma
// alerts, so no separate watchdog is needed.
//
// The push URL is a secret: its token is in the path. It is read only from
// the environment variable named by push_url_env, and it is never logged or
// put in an error.
//
// The Kuma monitor itself (interval 90 s, retries 0, Telegram attached) is
// operator setup, not code.
package uptimekuma

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// Name is the registered name of the output.
const Name = "uptime_kuma"

// Defaults and limits of the options.
const (
	defaultInterval   = 30 * time.Second
	defaultStaleAfter = 10 * time.Second
	defaultTimeout    = 5 * time.Second
	defaultRetries    = 2
	defaultDownAt     = "throttle"
	minInterval       = time.Second
	maxInterval       = 10 * time.Minute
	backoffBase       = time.Second
)

// queueSize bounds the pushes waiting for the worker.
const queueSize = 16

func init() { plugin.RegisterOutput(Name, New) }

// levelRanks maps each level name to its number, 1 (warn) to 5 (poweroff).
var levelRanks = map[string]int{
	"warn":        1,
	"throttle":    2,
	"lock_clocks": 3,
	"pause":       4,
	"poweroff":    5,
}

// options holds the YAML options of the output.
type options struct {
	PushURLEnv string         `yaml:"push_url_env"`
	Interval   *time.Duration `yaml:"interval"`
	DownAt     string         `yaml:"down_at"`
	StaleAfter *time.Duration `yaml:"stale_after"`
	Timeout    *time.Duration `yaml:"timeout"`
	Retries    *int           `yaml:"retries"`
	// MinLevel is read by the event dispatcher, never by this output.
	MinLevel any `yaml:"min_level"`
}

// settings are the resolved, validated options.
type settings struct {
	interval   time.Duration
	staleAfter time.Duration
	timeout    time.Duration
	retries    int
	downRank   int
	backoff    time.Duration
}

// Output pushes heartbeats and alerts to Uptime Kuma. It implements
// plugin.Output, plugin.Starter, plugin.HealthChecker and plugin.SampleSink.
type Output struct {
	cfg    settings
	base   *url.URL // holds the secret token: never logged
	clock  func() time.Time
	client *http.Client
	log    *slog.Logger
	queue  chan push

	mu sync.Mutex // guards every field below

	level      int
	levelName  string
	latched    bool
	poweroff   bool
	signalLost bool
	degraded   map[string]bool

	lastSample time.Time
	haveSample bool
	maxPin     float64
	havePin    bool
	lastAlert  string

	dropped uint64
	pushErr error

	closed  bool
	started bool
	cancel  context.CancelFunc
	done    chan struct{}
}

var (
	_ plugin.Output        = (*Output)(nil)
	_ plugin.Starter       = (*Output)(nil)
	_ plugin.HealthChecker = (*Output)(nil)
	_ plugin.SampleSink    = (*Output)(nil)
)

// New builds the output from its YAML options and environment.
func New(cfg plugin.OutputConfig, env plugin.Env) (plugin.Output, error) {
	var o options
	if err := plugin.DecodeOptions(cfg.Raw, &o); err != nil {
		return nil, fmt.Errorf("uptime_kuma: %w", err)
	}
	base, err := pushBaseURL(o.PushURLEnv, env)
	if err != nil {
		return nil, err
	}
	s, err := o.settings()
	if err != nil {
		return nil, err
	}
	log := env.Logger
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return newWithClock(s, base, time.Now, &http.Client{}, log), nil
}

// settings validates the options and fills in the defaults.
func (o options) settings() (settings, error) {
	s := settings{
		interval:   defaultInterval,
		staleAfter: defaultStaleAfter,
		timeout:    defaultTimeout,
		retries:    defaultRetries,
		backoff:    backoffBase,
	}
	var err error
	if o.Interval != nil {
		if *o.Interval < minInterval || *o.Interval > maxInterval {
			return settings{}, fmt.Errorf("uptime_kuma: interval: must be from %s to %s, got %s", minInterval, maxInterval, *o.Interval)
		}
		s.interval = *o.Interval
	}
	if s.staleAfter, err = positive("stale_after", o.StaleAfter, defaultStaleAfter); err != nil {
		return settings{}, err
	}
	if s.timeout, err = positive("timeout", o.Timeout, defaultTimeout); err != nil {
		return settings{}, err
	}
	if o.Retries != nil {
		if *o.Retries < 0 {
			return settings{}, fmt.Errorf("uptime_kuma: retries: must be 0 or more, got %d", *o.Retries)
		}
		s.retries = *o.Retries
	}
	s.downRank = levelRanks[defaultDownAt]
	if o.DownAt != "" {
		rank, ok := levelRanks[o.DownAt]
		if !ok {
			return settings{}, fmt.Errorf("uptime_kuma: down_at: unknown level %q", o.DownAt)
		}
		s.downRank = rank
	}
	return s, nil
}

// positive returns d, or def when d is nil, and rejects a value of 0 or less.
func positive(key string, d *time.Duration, def time.Duration) (time.Duration, error) {
	if d == nil {
		return def, nil
	}
	if *d <= 0 {
		return 0, fmt.Errorf("uptime_kuma: %s: must be greater than 0, got %s", key, *d)
	}
	return *d, nil
}

// pushBaseURL reads the push URL from the variable named by push_url_env. The
// error names the variable, never its value, and the URL is not parsed into
// an error either, since url.Parse errors repeat the input.
func pushBaseURL(varName string, env plugin.Env) (*url.URL, error) {
	if varName == "" {
		return nil, errors.New("uptime_kuma: push_url_env is required")
	}
	var raw string
	var ok bool
	if env.Lookup != nil {
		raw, ok = env.Lookup(varName)
	}
	if !ok || raw == "" {
		return nil, fmt.Errorf("uptime_kuma: push_url_env: environment variable %s is not set", varName)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("uptime_kuma: push_url_env: environment variable %s is not an http or https URL", varName)
	}
	return u, nil
}

// newWithClock builds an output with the given clock and HTTP client. Tests
// use it to run with short intervals and a fake clock.
func newWithClock(s settings, base *url.URL, clock func() time.Time, client *http.Client, log *slog.Logger) *Output {
	return &Output{
		cfg:       s,
		base:      base,
		clock:     clock,
		client:    client,
		log:       log,
		queue:     make(chan push, queueSize),
		levelName: "ok",
		degraded:  map[string]bool{},
	}
}

// Name returns the registered name.
func (*Output) Name() string { return Name }

// Observe records that a sample arrived: it is the health signal for the
// heartbeats, and it gives the pin maximum. It never blocks.
func (o *Output) Observe(s plugin.Snapshot) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.lastSample, o.haveSample = o.clock(), true
	o.maxPin, o.havePin = maxPin(s.Values)
}

// Health returns the error of the last failed push, or nil after a
// successful one.
func (o *Output) Health() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.pushErr
}

// Dropped returns how many alert and state pushes were dropped because the
// queue was full. The next heartbeat restates the state.
func (o *Output) Dropped() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.dropped
}

// Start starts the worker that sends the heartbeats and the pushes. The host
// calls it once.
func (o *Output) Start(ctx context.Context) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return errClosed
	}
	if o.started {
		return errors.New("uptime_kuma: already started")
	}
	o.started = true
	ctx, cancel := context.WithCancel(ctx)
	o.cancel = cancel
	o.done = make(chan struct{})
	go o.run(ctx, o.done)
	return nil
}

// Close stops the worker and waits for it. It sends no push. It is safe to
// call more than once.
func (o *Output) Close() error {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil
	}
	o.closed = true
	cancel, done := o.cancel, o.done
	o.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	return nil
}

// run sends the queued pushes and, on each tick, a heartbeat while the daemon
// is healthy.
func (o *Output) run(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	t := time.NewTicker(o.cfg.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			o.heartbeat()
		case p := <-o.queue:
			o.deliver(ctx, p)
		}
	}
}

// heartbeat queues an "up" or "down" push when a sample arrived within
// stale_after. Without a fresh sample nothing is sent, so Kuma sees the
// missing push. A full queue drops the heartbeat silently.
func (o *Output) heartbeat() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.haveSample || o.clock().Sub(o.lastSample) > o.cfg.staleAfter {
		return
	}
	o.enqueue(o.statePush(o.down()))
}

var errClosed = errors.New("uptime_kuma: closed")
