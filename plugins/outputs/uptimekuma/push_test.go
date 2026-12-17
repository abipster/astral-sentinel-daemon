package uptimekuma

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestBuildURL_SetsStatusAndMsgAndDropsPing(t *testing.T) {
	base, _ := url.Parse("https://kuma.invalid/api/push/TOKEN?ping=&keep=1")
	got := buildURL(base, statusDown, "throttle: latched")
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("status") != "down" || q.Get("msg") != "throttle: latched" {
		t.Errorf("query = %v", q)
	}
	if q.Has("ping") {
		t.Error("ping must be removed")
	}
	if q.Get("keep") != "1" {
		t.Error("other query values must be kept")
	}
	if u.Path != "/api/push/TOKEN" {
		t.Errorf("path = %q", u.Path)
	}
	if base.RawQuery != "ping=&keep=1" {
		t.Error("buildURL must not change the base URL")
	}
}

func TestRetry_ServerErrorsThenSuccess(t *testing.T) {
	k := newFakeKuma(t, func(n int) int {
		if n < 3 {
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	})
	o := newTestOutput(t, k.pushURL(), nil, func(s *settings) { s.retries = 2 })
	if err := o.send(context.Background(), push{status: statusUp, msg: "x"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if n := k.n.Load(); n != 3 {
		t.Errorf("attempts = %d, want 3", n)
	}
}

func TestRetry_TooManyRequestsIsRetried(t *testing.T) {
	k := newFakeKuma(t, func(n int) int {
		if n == 1 {
			return http.StatusTooManyRequests
		}
		return http.StatusNoContent
	})
	o := newTestOutput(t, k.pushURL(), nil, func(s *settings) { s.retries = 1 })
	if err := o.send(context.Background(), push{status: statusUp, msg: "x"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if n := k.n.Load(); n != 2 {
		t.Errorf("attempts = %d, want 2", n)
	}
}

func TestRetry_ClientErrorIsNotRetried(t *testing.T) {
	k := newFakeKuma(t, func(int) int { return http.StatusNotFound })
	o := newTestOutput(t, k.pushURL(), nil, func(s *settings) { s.retries = 2 })
	o.deliver(context.Background(), push{status: statusUp, msg: "x"})
	if n := k.n.Load(); n != 1 {
		t.Errorf("attempts = %d, want exactly 1", n)
	}
	err := o.Health()
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("Health = %v, want the 404 error", err)
	}
}

func TestHealth_ClearsAfterASuccess(t *testing.T) {
	code := http.StatusInternalServerError
	k := newFakeKuma(t, func(int) int { return code })
	o := newTestOutput(t, k.pushURL(), nil, func(s *settings) { s.retries = 0 })
	o.deliver(context.Background(), push{status: statusUp, msg: "x"})
	if o.Health() == nil {
		t.Fatal("Health must report the failed push")
	}
	code = http.StatusOK
	o.deliver(context.Background(), push{status: statusUp, msg: "x"})
	if err := o.Health(); err != nil {
		t.Errorf("Health after a success = %v", err)
	}
}

func TestTimeout_IsBoundedPerAttempt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)
	o := newTestOutput(t, srv.URL+"/push", nil, func(s *settings) {
		s.timeout = 50 * time.Millisecond
		s.retries = 1
	})
	start := time.Now()
	err := o.send(context.Background(), push{status: statusUp, msg: "x"})
	if err == nil {
		t.Fatal("want a timeout error")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Errorf("two attempts with a 50 ms timeout took %s", d)
	}
}

// TestRedaction_TokenNeverInLogsOrErrors checks Rule 7 for both a server
// error and a network error: the token in the path appears nowhere.
func TestRedaction_TokenNeverInLogsOrErrors(t *testing.T) {
	const token = "TOKEN-abc123"
	tests := []struct {
		name string
		kill bool
		code int
	}{
		{"server error", false, http.StatusInternalServerError},
		{"network error", true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := newFakeKuma(t, func(int) int { return tt.code })
			log, buf := recordingLogger()
			o := newTestOutput(t, k.pushURL(), log, func(s *settings) { s.retries = 1 })
			if tt.kill {
				k.srv.Close()
			}
			o.deliver(context.Background(), push{status: statusDown, msg: "throttle: latched"})
			err := o.Health()
			if err == nil {
				t.Fatal("want a push error")
			}
			for _, text := range []string{err.Error(), buf.String()} {
				if strings.Contains(text, token) || strings.Contains(text, "/api/push") {
					t.Errorf("the token or path leaked: %q", text)
				}
			}
			if !strings.Contains(buf.String(), "uptime_kuma push failed") {
				t.Errorf("the failed push was not logged: %q", buf.String())
			}
		})
	}
}

func TestUnwrapURLError_ReturnsTheInnerError(t *testing.T) {
	inner := errors.New("connection refused")
	got := unwrapURLError(&url.Error{Op: "Get", URL: "https://kuma.invalid/TOKEN", Err: inner})
	if !errors.Is(got, inner) || strings.Contains(got.Error(), "TOKEN") {
		t.Errorf("unwrapURLError = %v", got)
	}
	plain := errors.New("plain")
	if unwrapURLError(plain) != plain {
		t.Error("a non-URL error must be returned as is")
	}
}

func TestDeliver_CancelledPushIsNotRecorded(t *testing.T) {
	k := newFakeKuma(t, func(int) int { return http.StatusInternalServerError })
	o := newTestOutput(t, k.pushURL(), nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	o.deliver(ctx, push{status: statusUp, msg: "x"})
	if err := o.Health(); err != nil {
		t.Errorf("a cancelled push must not set Health: %v", err)
	}
}
