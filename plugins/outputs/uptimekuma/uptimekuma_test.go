package uptimekuma

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// syncBuf is a log sink that is safe for concurrent writes.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// recordingLogger returns a logger that writes every line to the buffer.
func recordingLogger() (*slog.Logger, *syncBuf) {
	buf := &syncBuf{}
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

// fakeKuma is an httptest Kuma. It records the query of every push, and it
// answers with the status code code(n), where n counts from 1.
type fakeKuma struct {
	srv  *httptest.Server
	reqs chan url.Values
	n    atomic.Int32
}

func newFakeKuma(t *testing.T, code func(n int) int) *fakeKuma {
	t.Helper()
	k := &fakeKuma{reqs: make(chan url.Values, 1000)}
	k.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(k.n.Add(1))
		k.reqs <- r.URL.Query()
		status := http.StatusOK
		if code != nil {
			status = code(n)
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(k.srv.Close)
	return k
}

// pushURL is the push URL of the fake server, with a token in the path.
func (k *fakeKuma) pushURL() string { return k.srv.URL + "/api/push/TOKEN-abc123" }

// nextPush waits for the next push and returns its query.
func nextPush(t *testing.T, k *fakeKuma) url.Values {
	t.Helper()
	select {
	case q := <-k.reqs:
		return q
	case <-time.After(2 * time.Second):
		t.Fatal("no push within 2s")
		return nil
	}
}

// waitStatus reads pushes until one has the given status, and returns it.
func waitStatus(t *testing.T, k *fakeKuma, status string) url.Values {
	t.Helper()
	for range 50 {
		if q := nextPush(t, k); q.Get("status") == status {
			return q
		}
	}
	t.Fatalf("no push with status %s", status)
	return nil
}

// testSettings are short, real-time settings for the tests.
func testSettings() settings {
	return settings{
		interval:   20 * time.Millisecond,
		staleAfter: time.Hour,
		timeout:    time.Second,
		retries:    0,
		downRank:   2,
		backoff:    time.Millisecond,
	}
}

// newTestOutput builds an output that pushes to base, with settings changed
// by mod, and closes it when the test ends.
func newTestOutput(t *testing.T, base string, log *slog.Logger, mod func(*settings)) *Output {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	s := testSettings()
	if mod != nil {
		mod(&s)
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	o := newWithClock(s, u, time.Now, http.DefaultClient, log)
	t.Cleanup(func() { _ = o.Close() })
	return o
}

// env returns a plugin.Env that reads the given variables.
func env(vars map[string]string) plugin.Env {
	return plugin.Env{Lookup: func(name string) (string, bool) {
		v, ok := vars[name]
		return v, ok
	}}
}

// cfg is the output config of a YAML block.
func cfg(block string) plugin.OutputConfig {
	return plugin.OutputConfig{Name: Name, Raw: []byte(block)}
}

func TestFactory_ReadsURLOnlyFromEnvironment(t *testing.T) {
	out, err := New(cfg("type: uptime_kuma\npush_url_env: KUMA_PUSH_URL\ninterval: 30s\n"),
		env(map[string]string{"KUMA_PUSH_URL": "http://kuma.invalid/api/push/TOKEN"}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	o := out.(*Output)
	if o.cfg.interval != 30*time.Second {
		t.Errorf("interval = %s, want 30s", o.cfg.interval)
	}
	if o.cfg.downRank != 2 {
		t.Errorf("down_at rank = %d, want 2 (throttle)", o.cfg.downRank)
	}
	if o.cfg.staleAfter != 10*time.Second || o.cfg.timeout != 5*time.Second || o.cfg.retries != 2 {
		t.Errorf("defaults = stale %s timeout %s retries %d", o.cfg.staleAfter, o.cfg.timeout, o.cfg.retries)
	}
	if o.Name() != Name {
		t.Errorf("Name = %q", o.Name())
	}
}

func TestFactory_MissingOrInvalidURLIsAConfigError(t *testing.T) {
	const secret = "SECRET-TOKEN-value"
	tests := []struct {
		name string
		vars map[string]string
		want string
	}{
		{"unset", map[string]string{}, "KUMA_PUSH_URL"},
		{"empty", map[string]string{"KUMA_PUSH_URL": ""}, "KUMA_PUSH_URL"},
		{"ftp scheme", map[string]string{"KUMA_PUSH_URL": "ftp://host/" + secret}, "KUMA_PUSH_URL"},
		{"no host", map[string]string{"KUMA_PUSH_URL": "https:///" + secret}, "KUMA_PUSH_URL"},
		{"not a URL", map[string]string{"KUMA_PUSH_URL": "%%" + secret}, "KUMA_PUSH_URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(cfg("push_url_env: KUMA_PUSH_URL\n"), env(tt.vars))
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), "push_url_env") || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q must name push_url_env and %s", err, tt.want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error %q holds the value", err)
			}
		})
	}
}

func TestFactory_PushURLEnvIsRequired(t *testing.T) {
	_, err := New(cfg("interval: 30s\n"), env(nil))
	if err == nil || !strings.Contains(err.Error(), "push_url_env") {
		t.Fatalf("error = %v, want one naming push_url_env", err)
	}
}

func TestFactory_InlineURLIsRejected(t *testing.T) {
	_, err := New(cfg("push_url: http://kuma.invalid/api/push/TOKEN\n"), env(nil))
	if err == nil || !strings.Contains(err.Error(), "push_url") {
		t.Fatalf("error = %v, want one naming the unknown key push_url", err)
	}
	if strings.Contains(err.Error(), "TOKEN") {
		t.Errorf("error %q holds the URL", err)
	}
}

func TestFactory_InvalidOptionsAreErrors(t *testing.T) {
	tests := []struct {
		option string
		key    string
	}{
		{"interval: 0s", "interval"},
		{"interval: 11m", "interval"},
		{"interval: 500ms", "interval"},
		{"down_at: nope", "down_at"},
		{"timeout: -1s", "timeout"},
		{"stale_after: 0s", "stale_after"},
		{"retries: -1", "retries"},
		{"unknown: 1", "unknown"},
	}
	vars := map[string]string{"KUMA_PUSH_URL": "http://kuma.invalid/api/push/TOKEN"}
	for _, tt := range tests {
		t.Run(tt.option, func(t *testing.T) {
			block := "push_url_env: KUMA_PUSH_URL\n" + tt.option + "\n"
			_, err := New(cfg(block), env(vars))
			if err == nil || !strings.Contains(err.Error(), tt.key) {
				t.Fatalf("error = %v, want one naming %s", err, tt.key)
			}
		})
	}
}

func TestFactory_IntervalBoundsAreAccepted(t *testing.T) {
	vars := map[string]string{"KUMA_PUSH_URL": "https://kuma.invalid/api/push/TOKEN"}
	for _, block := range []string{"interval: 1s", "interval: 10m", "down_at: poweroff", "min_level: throttle", "retries: 0"} {
		if _, err := New(cfg("push_url_env: KUMA_PUSH_URL\n"+block+"\n"), env(vars)); err != nil {
			t.Errorf("%s: %v", block, err)
		}
	}
}

func TestRegistered(t *testing.T) {
	f, ok := plugin.LookupOutput(Name)
	if !ok || f == nil {
		t.Fatal("uptime_kuma is not registered")
	}
}

func TestStart_TwiceIsAnError(t *testing.T) {
	o := newTestOutput(t, "http://kuma.invalid/push", nil, nil)
	if err := o.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := o.Start(context.Background()); err == nil {
		t.Fatal("second Start must fail")
	}
}

func TestHeartbeat_UpWithPinMaximum(t *testing.T) {
	k := newFakeKuma(t, nil)
	o := newTestOutput(t, k.pushURL(), nil, nil)
	if err := o.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	o.Observe(plugin.Snapshot{Values: map[string]float64{"gpu.pin1.current": 11.8, "gpu.pin2.current": 9.2, "gpu.pin_current_max": 99}})
	q := waitStatus(t, k, "up")
	if q.Get("msg") != "max pin 11.8 A" {
		t.Errorf("msg = %q, want %q", q.Get("msg"), "max pin 11.8 A")
	}
	if q.Has("ping") {
		t.Error("ping must not be sent")
	}
}

func TestHeartbeat_NoPinData(t *testing.T) {
	k := newFakeKuma(t, nil)
	o := newTestOutput(t, k.pushURL(), nil, nil)
	if err := o.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	o.Observe(plugin.Snapshot{})
	if q := waitStatus(t, k, "up"); q.Get("msg") != "no pin data" {
		t.Errorf("msg = %q, want no pin data", q.Get("msg"))
	}
}

func TestHeartbeat_DownAtThrottle(t *testing.T) {
	k := newFakeKuma(t, nil)
	o := newTestOutput(t, k.pushURL(), nil, nil)
	if err := o.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	o.Observe(plugin.Snapshot{})
	if err := o.Handle(context.Background(), levelEvent(2, "throttle")); err != nil {
		t.Fatal(err)
	}
	q := waitStatus(t, k, "down")
	if !strings.HasPrefix(q.Get("msg"), "throttle:") {
		t.Errorf("msg = %q, want a throttle: prefix", q.Get("msg"))
	}
}

func TestHeartbeat_StopsWhenSampleIsStale(t *testing.T) {
	k := newFakeKuma(t, nil)
	clk := &fakeClock{now: time.Unix(1000, 0)}
	u, _ := url.Parse(k.pushURL())
	s := testSettings()
	s.staleAfter = 100 * time.Millisecond
	o := newWithClock(s, u, clk.Now, http.DefaultClient, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { _ = o.Close() })
	if err := o.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	o.Observe(plugin.Snapshot{})
	waitStatus(t, k, "up")

	clk.Add(time.Second) // the sample is now older than stale_after
	drain(k)
	select {
	case q := <-k.reqs:
		t.Fatalf("push %v sent while the sample is stale", q)
	case <-time.After(200 * time.Millisecond):
	}

	o.Observe(plugin.Snapshot{}) // a sample arrives: heartbeats resume
	waitStatus(t, k, "up")
}

func TestHeartbeat_NoSampleNoPush(t *testing.T) {
	k := newFakeKuma(t, nil)
	o := newTestOutput(t, k.pushURL(), nil, nil)
	if err := o.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case q := <-k.reqs:
		t.Fatalf("push %v sent without any sample", q)
	case <-time.After(200 * time.Millisecond):
	}
}

// drain discards the pushes waiting on the fake server.
func drain(k *fakeKuma) {
	for {
		select {
		case <-k.reqs:
		default:
			return
		}
	}
}

func TestClose_StopsThePluginAndIsIdempotent(t *testing.T) {
	k := newFakeKuma(t, nil)
	o := newTestOutput(t, k.pushURL(), nil, nil)
	if err := o.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	o.Observe(plugin.Snapshot{})
	waitStatus(t, k, "up")

	start := time.Now()
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("Close took %s", d)
	}
	drain(k)
	before := k.n.Load()
	time.Sleep(100 * time.Millisecond)
	if after := k.n.Load(); after != before {
		t.Errorf("%d pushes after Close", after-before)
	}
	if err := o.Handle(context.Background(), alertEvent("latched", "reseat or replace the cable", nil)); err == nil {
		t.Error("Handle after Close must return an error")
	}
	if err := o.Start(context.Background()); err == nil {
		t.Error("Start after Close must fail")
	}
}

func TestClose_WithoutStart(t *testing.T) {
	o := newTestOutput(t, "http://kuma.invalid/push", nil, nil)
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
}

// fakeClock is a clock the test moves by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}
