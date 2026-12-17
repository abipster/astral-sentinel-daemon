package host_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/host"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

func TestHost_BuiltFromConfig(t *testing.T) {
	s := put(t, func() any { return &fakeSource{} })
	o := put(t, func() any { return &fakeOutput{} })
	a1 := put(t, func() any { return &fakeAction{} })
	a2 := put(t, func() any { return &fakeAction{value: "second"} })
	c := cfg(t, "{type: tsource, id: "+s+"}", block("toutput", o), block("taction", a1)+", "+block("taction", a2))
	h := newHost(t, c)

	if got := len(h.Sources()); got != 1 {
		t.Errorf("Sources() has %d, want 1", got)
	}
	acts := h.Actions(config.LevelThrottle)
	if len(acts) != 2 || acts[0].Name() != "taction" {
		t.Fatalf("Actions(throttle) = %v", acts)
	}
	if len(h.Actions(config.LevelPause)) != 0 {
		t.Error("a level with no actions has some")
	}
	paths := []string{}
	for _, st := range h.Status() {
		paths = append(paths, st.Path)
	}
	want := "outputs[0] levels.throttle.actions[0] levels.throttle.actions[1] sources[0]"
	if strings.Join(paths, " ") != want {
		t.Errorf("status paths = %v, want %q", paths, want)
	}
}

func TestHost_SourceOptionsReachTheFactory(t *testing.T) {
	s := put(t, func() any { return &fakeSource{} })
	c := cfg(t, "{type: tsource, id: "+s+"}", "", "")
	newHost(t, c)
	got, _ := seen.Load("tsource")
	sc := got.(plugin.SourceConfig)
	if sc.Name != "tsource" || !strings.Contains(string(sc.Raw), "id: "+s) {
		t.Errorf("SourceConfig = %q %q", sc.Name, sc.Raw)
	}
	if strings.Contains(string(sc.Raw), "type") {
		t.Errorf("Raw still holds the type key: %q", sc.Raw)
	}
}

func TestHost_SourceBareNameGetsNilRaw(t *testing.T) {
	c := cfg(t, "tbare", "", "")
	newHost(t, c)
	got, _ := seen.Load("tbare")
	if sc := got.(plugin.SourceConfig); sc.Name != "tbare" || sc.Raw != nil {
		t.Errorf("SourceConfig = %+v, want Name tbare and nil Raw", sc)
	}
}

func TestHost_UnknownTypes(t *testing.T) {
	ok := put(t, func() any { return &fakeOutput{} })
	tests := []struct {
		name, sources, outputs, actions, path string
	}{
		{"source", "tsource, nope", "", "", "sources[1]"},
		{"output", "", block("toutput", ok) + ", {type: nope}", "", "outputs[1]"},
		{"action", "", "", "{type: nope}", "levels.throttle.actions[0]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := put(t, func() any { return &fakeSource{} })
			src := "{type: tsource, id: " + s + "}"
			if tt.sources != "" {
				src += ", nope"
			}
			_, err := host.New(cfg(t, src, tt.outputs, tt.actions), env())
			es := asErrors(t, err)
			if len(es) != 1 || es[0].Path != tt.path {
				t.Fatalf("errors = %v, want one at %s", es, tt.path)
			}
			msg := es[0].Message
			if !strings.Contains(msg, `"nope"`) || !strings.Contains(msg, "registered:") {
				t.Errorf("message = %q, want the type and the registered names", msg)
			}
		})
	}
}

func TestHost_NoPluginRegisteredNamesNone(t *testing.T) {
	c := cfg(t, "tbare2", "", "")
	_, err := host.New(c, env())
	if es := asErrors(t, err); !strings.Contains(es[0].Message, "registered") {
		t.Errorf("message = %q", es[0].Message)
	}
}

func TestHost_FactoryOptionErrorCarriesPath(t *testing.T) {
	s := put(t, func() any { return &fakeSource{} })
	c := cfg(t, "{type: tsource, id: "+s+"}", "", "{type: taction, id: x, bogus: 1}")
	_, err := host.New(c, env())
	es := asErrors(t, err)
	if len(es) != 1 || es[0].Path != "levels.throttle.actions[0]" || !strings.Contains(es[0].Message, "bogus") {
		t.Fatalf("errors = %v", es)
	}
}

func TestHost_AllErrorsAreReported(t *testing.T) {
	c := cfg(t, "nope1, nope2", "{type: nope3}", "{type: nope4}")
	_, err := host.New(c, env())
	if es := asErrors(t, err); len(es) != 4 {
		t.Fatalf("got %d errors, want 4: %v", len(es), es)
	}
}

func TestHost_FactoryPanicBecomesAnError(t *testing.T) {
	s := put(t, func() any { return &fakeSource{} })
	c := cfg(t, "{type: tsource, id: "+s+"}", "{type: tpanic}", "")
	_, err := host.New(c, env())
	es := asErrors(t, err)
	if len(es) != 1 || es[0].Path != "outputs[0]" {
		t.Fatalf("errors = %v", es)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("the panic value leaked: %v", err)
	}
}

func TestHost_FailedBuildClosesWhatWasBuilt(t *testing.T) {
	src := &fakeSource{}
	s := put(t, func() any { return src })
	c := cfg(t, "{type: tsource, id: "+s+"}", "{type: nope}", "")
	if _, err := host.New(c, env()); err == nil {
		t.Fatal("no error")
	}
	if src.closed.Load() != 1 {
		t.Errorf("source closed %d times, want 1", src.closed.Load())
	}
}

func TestHost_SecretsOnlyThroughEnv(t *testing.T) {
	s := put(t, func() any { return &fakeSource{} })
	c := cfg(t, "{type: tsource, id: "+s+"}", "{type: tsecret, token_env: TOK}", "")
	_, err := host.New(c, env())
	if err == nil || !strings.Contains(err.Error(), "TOK") {
		t.Fatalf("error = %v, want the variable name", err)
	}
	const secret = "s3cr3t-value"
	h, err := host.New(c, plugin.Env{Lookup: func(n string) (string, bool) { return secret, n == "TOK" }})
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range h.Status() {
		if strings.Contains(st.LastError+st.Path+st.Type, secret) {
			t.Errorf("status holds the secret: %+v", st)
		}
	}
}

func TestHost_StartFailureIsIsolated(t *testing.T) {
	s := put(t, func() any { return &fakeSource{} })
	bad := &starterOutput{startErr: errors.New("cannot listen")}
	good := &starterOutput{}
	b := put(t, func() any { return bad })
	g := put(t, func() any { return good })
	h := newHost(t, cfg(t, "{type: tsource, id: "+s+"}", block("toutput", b)+", "+block("toutput", g), ""))

	if err := h.Start(context.Background()); err != nil {
		t.Fatalf("Start = %v", err)
	}
	if err := h.Start(context.Background()); err != nil {
		t.Fatalf("second Start = %v", err)
	}
	st := h.Status()
	if st[0].State != host.StateFailed || st[0].LastError != "cannot listen" {
		t.Errorf("first = %+v", st[0])
	}
	if st[1].State != host.StateRunning {
		t.Errorf("second = %+v", st[1])
	}
	// A failed output gets no events; the healthy one does.
	h.Emit(plugin.Event{Kind: plugin.EventSample})
	stopHost(t, h)
	if bad.count() != 0 || good.count() != 1 {
		t.Errorf("bad got %d, good got %d events", bad.count(), good.count())
	}
}

func TestHost_StatusAsksHealth(t *testing.T) {
	s := put(t, func() any { return &fakeSource{} })
	o := &starterOutput{healthErr: errors.New("not listening")}
	id := put(t, func() any { return o })
	h := newHost(t, cfg(t, "{type: tsource, id: "+s+"}", block("toutput", id), ""))
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := h.Status()[0]; st.State != host.StateUnhealthy || st.LastError != "not listening" {
		t.Errorf("status = %+v", st)
	}
	o.healthErr = nil
	if st := h.Status()[0]; st.State != host.StateRunning {
		t.Errorf("status = %+v, want running again", st)
	}
	stopHost(t, h)
}

func stopHost(t *testing.T, h *host.Host) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.Stop(ctx); err != nil {
		t.Fatalf("Stop = %v", err)
	}
}

func TestHost_StopClosesEverythingOnce(t *testing.T) {
	src := &fakeSource{}
	out := &fakeOutput{closeCounter: closeCounter{err: errors.New("close failed")}}
	act := &fakeAction{closeCounter: closeCounter{panics: true}}
	s := put(t, func() any { return src })
	o := put(t, func() any { return out })
	a := put(t, func() any { return act })
	h := newHost(t, cfg(t, "{type: tsource, id: "+s+"}", block("toutput", o), block("taction", a)))
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	err1 := h.Stop(context.Background())
	err2 := h.Stop(context.Background())
	for name, c := range map[string]*closeCounter{"source": &src.closeCounter, "output": &out.closeCounter, "action": &act.closeCounter} {
		if c.closed.Load() != 1 {
			t.Errorf("%s closed %d times, want 1", name, c.closed.Load())
		}
	}
	if err1 == nil || !strings.Contains(err1.Error(), "close failed") || !errors.Is(err1, host.ErrPanic) {
		t.Errorf("Stop error = %v, want the close error and the panic", err1)
	}
	if err2 == nil || err1.Error() != err2.Error() {
		t.Errorf("second Stop = %v, want the same result", err2)
	}
	if err := h.Start(context.Background()); err == nil {
		t.Error("Start after Stop succeeded")
	}
}

func TestHost_StopWithoutStart(t *testing.T) {
	s := put(t, func() any { return &fakeSource{} })
	h := newHost(t, cfg(t, "{type: tsource, id: "+s+"}", "", ""))
	stopHost(t, h)
}

func TestHost_StopGivesUpDrainingAtTheDeadline(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	o := &fakeOutput{handle: func(ctx context.Context, _ plugin.Event) error {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}}
	s := put(t, func() any { return &fakeSource{} })
	id := put(t, func() any { return o })
	h := newHost(t, cfg(t, "{type: tsource, id: "+s+"}", block("toutput", id), ""), host.WithTimeout(time.Minute))
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		h.Emit(plugin.Event{})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_ = h.Stop(ctx)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Stop took %s", d)
	}
}

func TestHost_StopDrainsQueuedEvents(t *testing.T) {
	o := &fakeOutput{}
	s := put(t, func() any { return &fakeSource{} })
	id := put(t, func() any { return o })
	h := newHost(t, cfg(t, "{type: tsource, id: "+s+"}", block("toutput", id), ""))
	if err := h.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		h.Emit(plugin.Event{})
	}
	stopHost(t, h)
	if o.count() != 10 {
		t.Errorf("output got %d events, want 10", o.count())
	}
	h.Emit(plugin.Event{}) // after Stop: dropped, no panic
	if st := h.Status()[0]; st.Dropped != 1 || st.State != host.StateStopped {
		t.Errorf("status = %+v", st)
	}
}
