package api

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeCanceler struct {
	mu      sync.Mutex
	result  CancelResult
	err     error
	block   chan struct{}
	panics  bool
	reasons []string
}

func (f *fakeCanceler) CancelPoweroff(ctx context.Context, reason string) (CancelResult, error) {
	f.mu.Lock()
	f.reasons = append(f.reasons, reason)
	f.mu.Unlock()
	if f.panics {
		panic("boom")
	}
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return f.result, f.err
}

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func newTestServer(t *testing.T, p StatusProvider, c Canceler, now time.Time) *Server {
	t.Helper()
	s, err := New(p, c, Options{Now: func() time.Time { return now }, CancelTimeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func do(h http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader("ignored body")))
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("bad JSON %q: %v", rec.Body.String(), err)
	}
	return m
}

func TestStatus_ReportsSnapshot(t *testing.T) {
	st := Status{
		At: t0, Level: 2, LevelName: "throttle", Mode: "host",
		Sources: []SourceStatus{{"b", "available", ""}, {"a", "degraded", "slow"}},
		Values:  map[string]float64{"a": 1.5},
	}
	rec := do(newTestServer(t, fakeProvider{st}, &fakeCanceler{}, t0).Handler(), "GET", "/v1/status")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("code %d, type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	m := decode(t, rec)
	lvl := m["level"].(map[string]any)
	if lvl["number"] != 2.0 || lvl["name"] != "throttle" || m["mode"] != "host" || m["latched"] != false {
		t.Fatalf("body %v", m)
	}
	if m["countdown"] != nil {
		t.Fatalf("countdown = %v", m["countdown"])
	}
	if m["at"] != "2026-01-02T03:04:05Z" {
		t.Fatalf("at = %v", m["at"])
	}
	if v := m["values"].(map[string]any); len(v) != 1 || v["a"] != 1.5 {
		t.Fatalf("values %v", v)
	}
	src := m["sources"].([]any)
	if len(src) != 2 || src[0].(map[string]any)["name"] != "b" || src[1].(map[string]any)["reason"] != "slow" {
		t.Fatalf("sources %v", src)
	}
}

func TestStatus_Countdown(t *testing.T) {
	st := Status{LevelName: "poweroff", Countdown: &Countdown{
		Deadline: t0.Add(42500 * time.Millisecond), Total: 60 * time.Second, Armed: true, HardTrip: true, Rule: "r",
	}}
	now := t0
	s, _ := New(fakeProvider{st}, &fakeCanceler{}, Options{Now: func() time.Time { return now }})
	cd := func() map[string]any {
		return decode(t, do(s.Handler(), "GET", "/v1/status"))["countdown"].(map[string]any)
	}

	c := cd()
	if c["remaining_seconds"] != 42.5 || c["total_seconds"] != 60.0 || c["armed"] != true ||
		c["hard_trip"] != true || c["rule"] != "r" {
		t.Fatalf("countdown %v", c)
	}
	now = t0.Add(time.Minute)
	if c := cd(); c["remaining_seconds"] != 0.0 {
		t.Fatalf("remaining after deadline = %v", c["remaining_seconds"])
	}
}

func TestStatus_UnarmedCountdown(t *testing.T) {
	st := Status{Countdown: &Countdown{Deadline: t0.Add(time.Second), Total: time.Second}}
	m := decode(t, do(newTestServer(t, fakeProvider{st}, &fakeCanceler{}, t0).Handler(), "GET", "/v1/status"))
	if m["countdown"].(map[string]any)["armed"] != false {
		t.Fatalf("countdown %v", m["countdown"])
	}
}

func TestStatus_EmptyListsAndAbsentValues(t *testing.T) {
	st := Status{LevelName: "ok", Values: map[string]float64{"nan": math.NaN(), "inf": math.Inf(1), "ok": 0}}
	rec := do(newTestServer(t, fakeProvider{st}, &fakeCanceler{}, t0).Handler(), "GET", "/v1/status")
	body := rec.Body.String()
	if !strings.Contains(body, `"sources":[]`) {
		t.Fatalf("sources not []: %s", body)
	}
	v := decode(t, rec)["values"].(map[string]any)
	if _, ok := v["nan"]; ok || len(v) != 1 {
		t.Fatalf("values %v", v)
	}
	rec = do(newTestServer(t, fakeProvider{}, &fakeCanceler{}, t0).Handler(), "GET", "/v1/status")
	if !strings.Contains(rec.Body.String(), `"values":{}`) {
		t.Fatalf("values not {}: %s", rec.Body.String())
	}
}

func TestStatus_ZeroValueStore(t *testing.T) {
	var store Store
	m := decode(t, do(newTestServer(t, &store, &fakeCanceler{}, t0).Handler(), "GET", "/v1/status"))
	lvl := m["level"].(map[string]any)
	if lvl["number"] != 0.0 || lvl["name"] != "ok" || m["countdown"] != nil {
		t.Fatalf("body %v", m)
	}
}

func TestCancel_Running(t *testing.T) {
	c := &fakeCanceler{result: Cancelled}
	rec := do(newTestServer(t, fakeProvider{}, c, t0).Handler(), "POST", "/v1/cancel")
	if rec.Code != 200 || decode(t, rec)["result"] != "cancelled" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(c.reasons) != 1 || c.reasons[0] != "api" {
		t.Fatalf("reasons %v", c.reasons)
	}
}

func TestCancel_Idempotent(t *testing.T) {
	c := &fakeCanceler{result: NoCountdown}
	h := newTestServer(t, fakeProvider{}, c, t0).Handler()
	for range 2 {
		rec := do(h, "POST", "/v1/cancel")
		m := decode(t, rec)
		if rec.Code != 200 || m["result"] != "no_countdown" || m["message"] == "" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
}

func TestCancel_Failure(t *testing.T) {
	c := &fakeCanceler{err: errors.New("secret internal detail")}
	rec := do(newTestServer(t, fakeProvider{}, c, t0).Handler(), "POST", "/v1/cancel")
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "secret") ||
		decode(t, rec)["error"].(map[string]any)["code"] != "cancel_failed" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestCancel_CancelerPanic(t *testing.T) {
	c := &fakeCanceler{panics: true}
	rec := do(newTestServer(t, fakeProvider{}, c, t0).Handler(), "POST", "/v1/cancel")
	if rec.Code != 500 || decode(t, rec)["error"].(map[string]any)["code"] != "cancel_failed" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestCancel_Timeout(t *testing.T) {
	// The canceler ignores ctx, as a hung one would.
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	c := &hangingCanceler{block: block}
	s := newTestServer(t, fakeProvider{}, c, t0)
	start := time.Now()
	rec := do(s.Handler(), "POST", "/v1/cancel")
	if d := time.Since(start); d > time.Second {
		t.Fatalf("took %v", d)
	}
	if rec.Code != 503 || decode(t, rec)["error"].(map[string]any)["code"] != "cancel_timeout" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := do(s.Handler(), "GET", "/v1/status"); rec.Code != 200 {
		t.Fatalf("status after timeout: %d", rec.Code)
	}
}

type hangingCanceler struct{ block chan struct{} }

func (h *hangingCanceler) CancelPoweroff(context.Context, string) (CancelResult, error) {
	<-h.block
	return Cancelled, nil
}

func TestRouting_MethodAndPath(t *testing.T) {
	h := newTestServer(t, fakeProvider{}, &fakeCanceler{}, t0).Handler()
	tests := []struct {
		method, path string
		code         int
		errCode      string
		allow        string
	}{
		{"POST", "/v1/status", 405, "method_not_allowed", "GET"},
		{"GET", "/v1/cancel", 405, "method_not_allowed", "POST"},
		{"GET", "/v1/nope", 404, "not_found", ""},
		{"GET", "/status", 404, "not_found", ""},
		{"GET", "/v2/status", 404, "not_found", ""},
	}
	for _, tt := range tests {
		rec := do(h, tt.method, tt.path)
		if rec.Code != tt.code || rec.Header().Get("Allow") != tt.allow ||
			decode(t, rec)["error"].(map[string]any)["code"] != tt.errCode {
			t.Errorf("%s %s: %d allow=%q %s", tt.method, tt.path, rec.Code, rec.Header().Get("Allow"), rec.Body)
		}
	}
}

func TestPanic_IsContained(t *testing.T) {
	s := newTestServer(t, panicProvider{}, &fakeCanceler{result: Cancelled}, t0)
	rec := do(s.Handler(), "GET", "/v1/status")
	if rec.Code != 500 || decode(t, rec)["error"].(map[string]any)["code"] != "internal" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := do(s.Handler(), "POST", "/v1/cancel"); rec.Code != 200 {
		t.Fatalf("next request: %d", rec.Code)
	}
}

func TestStatus_ManyClientsWhileSetting(t *testing.T) {
	var store Store
	h := newTestServer(t, &store, &fakeCanceler{}, t0).Handler()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 2000 {
			store.Set(Status{Level: i % 6, LevelName: "l", Values: map[string]float64{"a": float64(i)}})
		}
	}()
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				if rec := do(h, "GET", "/v1/status"); rec.Code != 200 {
					t.Errorf("code %d", rec.Code)
				}
			}
		}()
	}
	wg.Wait()
	<-done
}

func TestWriteJSON_EncodeFailure(t *testing.T) {
	rec := httptest.NewRecorder()
	writeJSON(rec, 200, map[string]any{"bad": make(chan int)})
	if rec.Code != 500 || decode(t, rec)["error"].(map[string]any)["code"] != "internal" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestCancel_BusyWhileOneHangs(t *testing.T) {
	block := make(chan struct{})
	s := newTestServer(t, fakeProvider{}, &hangingCanceler{block: block}, t0)
	if rec := do(s.Handler(), "POST", "/v1/cancel"); rec.Code != 503 {
		t.Fatalf("first: %d", rec.Code)
	}
	rec := do(s.Handler(), "POST", "/v1/cancel")
	if rec.Code != 503 || decode(t, rec)["error"].(map[string]any)["code"] != "cancel_busy" {
		t.Fatalf("second: %d %s", rec.Code, rec.Body)
	}
	close(block)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if rec := do(s.Handler(), "POST", "/v1/cancel"); rec.Code == 200 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("slot never freed")
}

func TestCancel_ContextErrorIsTimeout(t *testing.T) {
	c := &ctxErrCanceler{}
	rec := do(newTestServer(t, fakeProvider{}, c, t0).Handler(), "POST", "/v1/cancel")
	if rec.Code != 503 || decode(t, rec)["error"].(map[string]any)["code"] != "cancel_timeout" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

type ctxErrCanceler struct{}

func (ctxErrCanceler) CancelPoweroff(ctx context.Context, _ string) (CancelResult, error) {
	<-ctx.Done()
	return "", ctx.Err()
}
