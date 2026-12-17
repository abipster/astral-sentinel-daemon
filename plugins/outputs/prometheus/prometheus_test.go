package prometheus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

func newOutput(t *testing.T, raw string) *Output {
	t.Helper()
	out, err := New(plugin.OutputConfig{Name: Name, Raw: []byte(raw)}, plugin.Env{})
	if err != nil {
		t.Fatal(err)
	}
	return out.(*Output)
}

func request(o *Output, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	o.Handler().ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func scrape(t *testing.T, o *Output) string {
	t.Helper()
	rec := request(o, http.MethodGet, "/metrics")
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	return rec.Body.String()
}

func hasLine(body, line string) bool {
	for _, l := range strings.Split(body, "\n") {
		if l == line {
			return true
		}
	}
	return false
}

func mustHave(t *testing.T, body string, lines ...string) {
	t.Helper()
	for _, l := range lines {
		if !hasLine(body, l) {
			t.Errorf("missing line %q in:\n%s", l, body)
		}
	}
}

func mustNotHave(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if strings.Contains(body, p) {
			t.Errorf("unexpected %q in:\n%s", p, body)
		}
	}
}

func fullSnapshot() plugin.Snapshot {
	return plugin.Snapshot{
		At:        time.Unix(1700000000, 0),
		Level:     3,
		LevelName: "throttle",
		Mode:      "vm",
		Values: map[string]float64{
			"gpu.pin1.current":    8.5,
			"gpu.pin6.voltage":    11.9,
			"gpu.pin_spread":      1.5,
			"gpu.power":           400,
			"gpu.power_limit":     450,
			"gpu.temperature":     65,
			"gpu.clock.graphics":  1800,
			"psu.rail12v.power":   300,
			"gpu.pin_current_max": 9,
		},
		Sources: []plugin.SourceState{
			{Name: "hwmon", State: "unavailable", Reason: "device_gone", Degraded: true, Errors: 4, Timeouts: 2},
			{Name: "nvml", State: "available"},
		},
		Loop:    plugin.LoopStats{Ticks: 10, Overruns: 1, DroppedEvents: 5, Last: 3 * time.Millisecond, Max: 9 * time.Millisecond, Sum: 30 * time.Millisecond},
		Plugins: []plugin.PluginCounters{{Kind: "output", Type: "notify", Errors: 1, Panics: 2, Timeouts: 3, Dropped: 4}},
	}
}

func TestPrometheus_SamplesAreExposed(t *testing.T) {
	o := newOutput(t, "")
	o.Observe(plugin.Snapshot{Values: map[string]float64{"gpu.power": 400, "gpu.pin_spread": 1.5}})
	body := scrape(t, o)
	mustHave(t, body, "astral_gpu_power 400", "astral_gpu_pin_spread 1.5")
	checkFamilies(t, body)
}

// checkFamilies checks every sample line has HELP and TYPE before it and that
// families and lines are sorted.
func checkFamilies(t *testing.T, body string) {
	t.Helper()
	var fams []string
	help, typ := map[string]bool{}, map[string]bool{}
	var lastLine, lastFam string
	for _, l := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, "# HELP "):
			name := strings.Fields(l)[2]
			help[name] = true
			fams = append(fams, name)
			lastFam, lastLine = name, ""
		case strings.HasPrefix(l, "# TYPE "):
			typ[strings.Fields(l)[2]] = true
		default:
			base := strings.TrimLeft(l[:strings.IndexAny(l, "{ ")], " ")
			base = strings.TrimSuffix(strings.TrimSuffix(base, "_sum"), "_count")
			if base != lastFam {
				t.Errorf("line %q is not under its family %q", l, lastFam)
			}
			if !help[base] || !typ[base] {
				t.Errorf("family %s lacks HELP or TYPE", base)
			}
			if lastLine != "" && l < lastLine {
				t.Errorf("lines not sorted: %q after %q", l, lastLine)
			}
			lastLine = l
		}
	}
	if !sort.StringsAreSorted(fams) {
		t.Errorf("families not sorted: %v", fams)
	}
}

func TestPrometheus_PinNamesBecomeALabel(t *testing.T) {
	o := newOutput(t, "")
	o.Observe(plugin.Snapshot{Values: map[string]float64{"gpu.pin1.current": 8, "gpu.pin6.voltage": 12}})
	mustHave(t, scrape(t, o), `astral_gpu_pin_current{pin="1"} 8`, `astral_gpu_pin_voltage{pin="6"} 12`)
}

func TestPrometheus_UnknownNamesMapGenerically(t *testing.T) {
	o := newOutput(t, "")
	o.Observe(plugin.Snapshot{Values: map[string]float64{"psu.rail12v.power": 300, "Odd-Name.x": 1}})
	mustHave(t, scrape(t, o), "astral_psu_rail12v_power 300", "astral_odd_name_x 1")
}

func TestPrometheus_MissingMetricIsAbsentNotZero(t *testing.T) {
	o := newOutput(t, "")
	o.Observe(plugin.Snapshot{Values: map[string]float64{"gpu.pin3.current": 7}})
	mustHave(t, scrape(t, o), `astral_gpu_pin_current{pin="3"} 7`)
	o.Observe(plugin.Snapshot{Values: map[string]float64{}})
	body := scrape(t, o)
	mustNotHave(t, body, `astral_gpu_pin_current`)
}

func TestPrometheus_LevelAndMode(t *testing.T) {
	o := newOutput(t, "")
	o.Observe(plugin.Snapshot{Level: 3, LevelName: "throttle", Mode: "vm"})
	mustHave(t, scrape(t, o),
		"astral_level 3", `astral_level_info{name="throttle"} 1`,
		`astral_mode{mode="vm"} 1`, `astral_mode{mode="host"} 0`, `astral_mode{mode="switching"} 0`)
}

func TestPrometheus_UnknownModeAndStateGetTheirOwnSeries(t *testing.T) {
	o := newOutput(t, "")
	o.Observe(plugin.Snapshot{Mode: "weird", Sources: []plugin.SourceState{{Name: "a", State: "odd"}}})
	mustHave(t, scrape(t, o), `astral_mode{mode="weird"} 1`, `astral_source_state{source="a",state="odd"} 1`,
		`astral_source_state{source="a",state="available"} 0`)
}

func TestPrometheus_NoModeNoLevelNameWhenEmpty(t *testing.T) {
	o := newOutput(t, "")
	o.Observe(plugin.Snapshot{})
	body := scrape(t, o)
	mustNotHave(t, body, "astral_mode", "astral_level_info")
	mustHave(t, body, "astral_level 0")
}

func TestPrometheus_SourceAvailabilityAndErrors(t *testing.T) {
	o := newOutput(t, "")
	o.Observe(fullSnapshot())
	mustHave(t, scrape(t, o),
		`astral_source_state{source="hwmon",state="unavailable"} 1`,
		`astral_source_state{source="hwmon",state="available"} 0`,
		`astral_source_state{source="hwmon",state="switching"} 0`,
		`astral_source_degraded{source="hwmon"} 1`,
		`astral_source_degraded{source="nvml"} 0`,
		`astral_source_read_errors_total{source="hwmon"} 4`,
		`astral_source_read_timeouts_total{source="hwmon"} 2`)
}

func TestPrometheus_LoopLatency(t *testing.T) {
	o := newOutput(t, "")
	o.Observe(fullSnapshot())
	body := scrape(t, o)
	mustHave(t, body,
		"astral_loop_latency_seconds_sum 0.03", "astral_loop_latency_seconds_count 10",
		"astral_loop_latency_last_seconds 0.003", "astral_loop_latency_max_seconds 0.009",
		"astral_loop_overruns_total 1", "astral_loop_ticks_total 10", "astral_loop_dropped_events_total 5",
		"# TYPE astral_loop_latency_seconds summary")
}

func TestPrometheus_PluginErrors(t *testing.T) {
	o := newOutput(t, "")
	o.Observe(fullSnapshot())
	mustHave(t, scrape(t, o),
		`astral_plugin_errors_total{kind="output",type="notify",reason="error"} 1`,
		`astral_plugin_errors_total{kind="output",type="notify",reason="panic"} 2`,
		`astral_plugin_errors_total{kind="output",type="notify",reason="timeout"} 3`,
		`astral_plugin_errors_total{kind="output",type="notify",reason="dropped"} 4`)
}

func TestPrometheus_EscapingAndSpecialFloats(t *testing.T) {
	o := newOutput(t, "")
	o.Observe(plugin.Snapshot{
		Sources: []plugin.SourceState{{Name: "a\"b\\c\nd", State: "available"}},
		Values:  map[string]float64{"x.nan": math.NaN(), "x.inf": math.Inf(1), "x.ninf": math.Inf(-1)},
	})
	body := scrape(t, o)
	mustHave(t, body, `astral_source_degraded{source="a\"b\\c\nd"} 0`,
		"astral_x_nan NaN", "astral_x_inf +Inf", "astral_x_ninf -Inf")
}

func TestPrometheus_HelpIsEscaped(t *testing.T) {
	if got := escapeHelp("a\\b\nc"); got != `a\\b\nc` {
		t.Errorf("escapeHelp = %q", got)
	}
}

func TestPrometheus_BeforeTheFirstSnapshot(t *testing.T) {
	o := newOutput(t, "")
	body := scrape(t, o)
	mustHave(t, body, "astral_snapshot_timestamp_seconds 0")
	mustNotHave(t, body, "astral_level", "astral_gpu", "astral_mode", "astral_loop", "astral_source")
	checkFamilies(t, body)
}

func TestPrometheus_SnapshotTimestamp(t *testing.T) {
	o := newOutput(t, "")
	o.Observe(fullSnapshot())
	mustHave(t, scrape(t, o), "astral_snapshot_timestamp_seconds 1.7e+09")
}

func TestPrometheus_HandleUpdatesLevelAndCountsEvents(t *testing.T) {
	o := newOutput(t, "")
	ctx := context.Background()
	for _, ev := range []plugin.Event{
		{Kind: plugin.EventLevelChange, Level: 4, LevelName: "cut"},
		{Kind: plugin.EventActionResult},
	} {
		if err := o.Handle(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	mustHave(t, scrape(t, o), "astral_level 4", `astral_level_info{name="cut"} 1`,
		`astral_events_total{kind="level_change"} 1`, `astral_events_total{kind="action_result"} 1`)

	_ = o.Handle(ctx, plugin.Event{Kind: eventRecovery, Level: 0, LevelName: "ok"})
	mustHave(t, scrape(t, o), "astral_level 0", `astral_level_info{name="ok"} 1`)
}

func TestPrometheus_OlderEventNeverOverwritesNewerLevel(t *testing.T) {
	o := newOutput(t, "")
	ctx := context.Background()
	t0 := time.Unix(1_700_000_000, 0)

	// An event queued before the snapshot that carries the newer level.
	_ = o.Handle(ctx, plugin.Event{At: t0, Kind: plugin.EventLevelChange, Level: 4, LevelName: "cut"})
	o.Observe(plugin.Snapshot{At: t0.Add(time.Second), Level: 2, LevelName: "throttle"})
	mustHave(t, scrape(t, o), "astral_level 2", `astral_level_info{name="throttle"} 1`)

	// A newer event still wins over the snapshot.
	_ = o.Handle(ctx, plugin.Event{At: t0.Add(2 * time.Second), Kind: plugin.EventLevelChange, Level: 3, LevelName: "vm"})
	mustHave(t, scrape(t, o), "astral_level 3", `astral_level_info{name="vm"} 1`)

	// An older snapshot never overwrites a newer event.
	o.Observe(plugin.Snapshot{At: t0.Add(time.Second), Level: 1, LevelName: "warn"})
	mustHave(t, scrape(t, o), "astral_level 3", `astral_level_info{name="vm"} 1`)
}

func TestPrometheus_ValueNeverReplacesAnotherFamily(t *testing.T) {
	o := newOutput(t, "")
	o.Observe(plugin.Snapshot{Level: 2, Values: map[string]float64{"level": 99, "a.b_c": 1, "a_b.c": 2}})
	body := scrape(t, o)
	mustHave(t, body, "astral_level 2", "astral_a_b_c 1")
	mustNotHave(t, body, "99", "astral_a_b_c 2")
}

func TestPrometheus_ObserveNeverBlocks(t *testing.T) {
	o := newOutput(t, "")
	o.addr = "127.0.0.1:0"
	if err := o.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.Close() }()
	// A client that sends a request and then never reads the response.
	conn, err := net.Dial("tcp", o.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = conn.Write([]byte("GET /metrics HTTP/1.1\r\nHost: x\r\n\r\n"))

	var worst time.Duration
	for i := range 1000 {
		s := fullSnapshot()
		s.Loop.Ticks = uint64(i)
		t0 := time.Now()
		o.Observe(s)
		worst = max(worst, time.Since(t0))
	}
	if worst > 50*time.Millisecond {
		t.Errorf("slowest Observe took %s", worst)
	}
}

func TestPrometheus_ScrapeSeesAWholeSnapshot(t *testing.T) {
	o := newOutput(t, "")
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			// Every field of one snapshot carries the same number.
			n := float64(i)
			o.Observe(plugin.Snapshot{Level: i % 6, Values: map[string]float64{"a.x": n, "a.y": n}})
		}
	}()
	for range 200 {
		body := scrape(t, o)
		var x, y string
		for _, l := range strings.Split(body, "\n") {
			if v, ok := strings.CutPrefix(l, "astral_a_x "); ok {
				x = v
			}
			if v, ok := strings.CutPrefix(l, "astral_a_y "); ok {
				y = v
			}
		}
		if x != y {
			t.Fatalf("torn snapshot: x=%s y=%s", x, y)
		}
	}
	close(stop)
	wg.Wait()
}

func TestPrometheus_Concurrency(t *testing.T) {
	o := newOutput(t, "")
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			for range 100 {
				o.Observe(fullSnapshot())
			}
		}()
		go func() {
			defer wg.Done()
			for range 100 {
				_ = o.Handle(context.Background(), plugin.Event{Kind: plugin.EventLevelChange, Level: 1})
			}
		}()
		go func() {
			defer wg.Done()
			for range 100 {
				request(o, http.MethodGet, "/metrics")
			}
		}()
	}
	wg.Wait()
}

// logs is a slog handler target that records the text.
type logs struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func TestPrometheus_ListenDefaultsToLoopback(t *testing.T) {
	var l logs
	env := plugin.Env{Logger: slog.New(slog.NewTextHandler(&l, nil))}
	out, err := New(plugin.OutputConfig{}, env)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.(*Output).addr; got != "127.0.0.1:9101" {
		t.Errorf("addr = %q", got)
	}
	if l.b.Len() != 0 {
		t.Errorf("default logged: %s", l.b.String())
	}
}

func TestPrometheus_OpenListenWarns(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:9101", "[::]:9101", ":9101"} {
		var l logs
		env := plugin.Env{Logger: slog.New(slog.NewTextHandler(&l, nil))}
		if _, err := New(plugin.OutputConfig{Raw: []byte("listen: '" + addr + "'")}, env); err != nil {
			t.Fatalf("%s: %v", addr, err)
		}
		if !strings.Contains(l.b.String(), "WARN") {
			t.Errorf("%s: no warning logged", addr)
		}
	}
	var l logs
	env := plugin.Env{Logger: slog.New(slog.NewTextHandler(&l, nil))}
	if _, err := New(plugin.OutputConfig{Raw: []byte("listen: 'localhost:9101'")}, env); err != nil || l.b.Len() != 0 {
		t.Errorf("localhost: err=%v log=%q", err, l.b.String())
	}
}

func TestPrometheus_BadOptions(t *testing.T) {
	tests := []struct{ name, raw, want string }{
		{"not host:port", "listen: nope", "listen"},
		{"port zero", "listen: '127.0.0.1:0'", "listen"},
		{"port too big", "listen: '127.0.0.1:70000'", "listen"},
		{"port not a number", "listen: '127.0.0.1:http'", "listen"},
		{"unknown key", "lisen: x", "lisen"},
		{"not a mapping", "- a", "mapping"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(plugin.OutputConfig{Raw: []byte(tt.raw)}, plugin.Env{})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to name %q", err, tt.want)
			}
		})
	}
}

func TestPrometheus_MinLevelIsAccepted(t *testing.T) {
	for _, raw := range []string{"min_level: warn", "type: prometheus\nmin_level: 2\nlisten: 127.0.0.1:9102"} {
		if _, err := New(plugin.OutputConfig{Raw: []byte(raw)}, plugin.Env{}); err != nil {
			t.Errorf("%q: %v", raw, err)
		}
	}
}

func TestPrometheus_StartAndClose(t *testing.T) {
	o := newOutput(t, "")
	o.addr = "127.0.0.1:0"
	if err := o.Health(); err == nil {
		t.Error("Health is nil before Start")
	}
	if err := o.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := o.Start(context.Background()); err != nil {
		t.Errorf("second Start: %v", err)
	}
	addr := o.Addr()
	o.Observe(plugin.Snapshot{Values: map[string]float64{"gpu.power": 400}})
	resp, err := http.Get("http://" + addr + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "astral_gpu_power 400") {
		t.Errorf("status %d body %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Content-Type") != contentType {
		t.Errorf("content type %q", resp.Header.Get("Content-Type"))
	}
	if err := o.Health(); err != nil {
		t.Errorf("Health = %v", err)
	}
	for range 2 {
		if err := o.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("port not free: %v", err)
	}
	_ = ln.Close()
	if o.Health() == nil {
		t.Error("Health is nil after Close")
	}
	if err := o.Start(context.Background()); err == nil {
		t.Error("Start after Close succeeded")
	}
}

func TestPrometheus_CloseWithoutStart(t *testing.T) {
	o := newOutput(t, "")
	if err := o.Close(); err != nil {
		t.Error(err)
	}
}

func TestPrometheus_PortInUse(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	o := newOutput(t, "")
	o.addr = taken.Addr().String()
	if err := o.Start(context.Background()); err == nil {
		t.Error("Start succeeded on a taken port")
	}
	if o.Close() != nil {
		t.Error("Close failed")
	}
}

func TestPrometheus_ServerFailureShowsInHealth(t *testing.T) {
	o := newOutput(t, "")
	o.addr = "127.0.0.1:0"
	if err := o.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.Close() }()
	_ = o.ln.Close() // the accept loop fails with a non-shutdown error
	deadline := time.Now().Add(2 * time.Second)
	for o.Health() == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if err := o.Health(); err == nil || !errors.Is(err, net.ErrClosed) {
		t.Errorf("Health = %v", err)
	}
}

func TestPrometheus_HTTPRules(t *testing.T) {
	o := newOutput(t, "")
	tests := []struct {
		method, path string
		code         int
	}{
		{"GET", "/metrics", 200}, {"HEAD", "/metrics", 200},
		{"GET", "/other", 404}, {"GET", "/", 404}, {"POST", "/other", 404},
		{"POST", "/metrics", 405}, {"PUT", "/metrics", 405},
	}
	for _, tt := range tests {
		t.Run(tt.method+tt.path, func(t *testing.T) {
			rec := request(o, tt.method, tt.path)
			if rec.Code != tt.code {
				t.Errorf("status %d, want %d", rec.Code, tt.code)
			}
			if tt.code == 200 && rec.Header().Get("Content-Type") != contentType {
				t.Errorf("content type %q", rec.Header().Get("Content-Type"))
			}
			if tt.code == 405 && rec.Header().Get("Allow") == "" {
				t.Error("no Allow header")
			}
		})
	}
}

func TestPrometheus_RegisteredAndOptional(t *testing.T) {
	f, ok := plugin.LookupOutput("prometheus")
	if !ok {
		t.Fatal("prometheus is not registered")
	}
	out, err := f(plugin.OutputConfig{Name: Name}, plugin.Env{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Name() != "prometheus" {
		t.Errorf("Name = %q", out.Name())
	}
	var (
		_ plugin.Starter       = out.(*Output)
		_ plugin.HealthChecker = out.(*Output)
		_ plugin.SampleSink    = out.(*Output)
	)
}

func TestPrometheus_LayeringAndNoNewDependency(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go tool not found")
	}
	out, err := exec.Command(goBin, "list", "-deps", "./internal/core/...").Output()
	if err != nil {
		t.Skipf("go list: %v", err) // not inside the module
	}
	if strings.Contains(string(out), "/plugins/") {
		t.Errorf("internal/core imports a plugin package")
	}
	// The plugin and the sink use the standard library and the module only.
	deps, err := exec.Command(goBin, "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range strings.Fields(string(deps)) {
		if strings.Contains(d, ".") && !strings.HasPrefix(d, "github.com/abipster/astral-sentinel-daemon") &&
			!strings.HasPrefix(d, "go.yaml.in/yaml") {
			t.Errorf("unexpected dependency %s", d)
		}
	}
}

func ExampleNew() {
	out, _ := New(plugin.OutputConfig{}, plugin.Env{})
	out.(*Output).Observe(plugin.Snapshot{Values: map[string]float64{"gpu.power": 400}})
	rec := httptest.NewRecorder()
	out.(*Output).Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	fmt.Println(strings.Contains(rec.Body.String(), "astral_gpu_power 400"))
	// Output: true
}
