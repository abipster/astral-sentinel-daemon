package journal

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
)

// lockedBuffer is a writer the journal's goroutine and the test can share. It
// fails its first failN writes.
type lockedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	failN int
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failN > 0 {
		b.failN--
		return 0, errors.New("disk full")
	}
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// gatedWriter blocks every Write until gate is closed. entered is closed on
// the first Write, so a test knows the writer is stuck.
type gatedWriter struct {
	gate    chan struct{}
	entered chan struct{}
	once    sync.Once
	out     lockedBuffer
}

func (g *gatedWriter) Write(p []byte) (int, error) {
	g.once.Do(func() { close(g.entered) })
	<-g.gate
	return g.out.Write(p)
}

func presetConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.LoadPreset()
	if err != nil {
		t.Fatalf("LoadPreset: %v", err)
	}
	return cfg
}

// closeJournal closes j and fails the test if the queue does not drain.
func closeJournal(t *testing.T, j *Journal) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := j.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// outputLines splits the written output into lines.
func outputLines(s string) []string {
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// parseLine splits a line into its priority and its key=value fields. Quoted
// values are unquoted.
func parseLine(t *testing.T, line string) (int, map[string]string) {
	t.Helper()
	if len(line) < 3 || line[0] != '<' || line[2] != '>' {
		t.Fatalf("line %q has no <N> priority prefix", line)
	}
	prio, err := strconv.Atoi(line[1:2])
	if err != nil {
		t.Fatalf("line %q: bad priority: %v", line, err)
	}
	fields := map[string]string{}
	rest := line[3:]
	for rest != "" {
		eq := strings.IndexByte(rest, '=')
		if eq <= 0 {
			t.Fatalf("line %q: field without a key at %q", line, rest)
		}
		key := rest[:eq]
		rest = rest[eq+1:]
		var val string
		if strings.HasPrefix(rest, `"`) {
			q, err := strconv.QuotedPrefix(rest)
			if err != nil {
				t.Fatalf("line %q: bad quoted value: %v", line, err)
			}
			if val, err = strconv.Unquote(q); err != nil {
				t.Fatalf("line %q: bad quoted value: %v", line, err)
			}
			rest = rest[len(q):]
		} else {
			end := strings.IndexByte(rest, ' ')
			if end < 0 {
				end = len(rest)
			}
			val, rest = rest[:end], rest[end:]
		}
		fields[key] = val
		rest = strings.TrimPrefix(rest, " ")
	}
	return prio, fields
}

// checkLine fails the test unless line has the priority prio and carries every
// field in want. It also fails on any field outside the whitelist.
func checkLine(t *testing.T, line string, prio int, want map[string]string) {
	t.Helper()
	gotPrio, fields := parseLine(t, line)
	if gotPrio != prio {
		t.Errorf("line %q: priority = %d, want %d", line, gotPrio, prio)
	}
	for k, v := range want {
		if got, ok := fields[k]; !ok || got != v {
			t.Errorf("line %q: %s = %q (present %v), want %q", line, k, got, ok, v)
		}
	}
	checkWhitelist(t, line, fields)
}

// checkWhitelist fails the test if a line has a field outside msg and the
// whitelist.
func checkWhitelist(t *testing.T, line string, fields map[string]string) {
	t.Helper()
	allowed := map[string]bool{"msg": true}
	for _, k := range fieldKeys {
		allowed[k] = true
	}
	for k := range fields {
		if !allowed[k] {
			t.Errorf("line %q: field %q is not whitelisted", line, k)
		}
	}
}

// escalation is a LevelChanged that escalates from ok to level, by the rule
// gpu.pin_current_max above 9.0 for 2s.
func escalation(level config.LevelName) policy.LevelChanged {
	return policy.LevelChanged{
		At:        time.Unix(100, 0),
		From:      policy.LevelOK,
		To:        level,
		Direction: policy.Escalate,
		Rule:      &policy.RuleRef{Metric: "gpu.pin_current_max", Above: 9.0, For: 2 * time.Second, Level: level},
		Metric:    "gpu.pin_current_max",
		Value:     9.1,
	}
}

func TestPriority(t *testing.T) {
	cases := map[config.LevelName]int{
		policy.LevelOK:         6,
		config.LevelWarn:       4,
		config.LevelThrottle:   3,
		config.LevelLockClocks: 3,
		config.LevelPause:      2,
		config.LevelPoweroff:   1,
	}
	for level, want := range cases {
		if got := Priority(level); got != want {
			t.Errorf("Priority(%q) = %d, want %d", level, got, want)
		}
	}
	if got := Priority("bogus"); got != prioError {
		t.Errorf("Priority of an unknown level = %d, want %d (error)", got, prioError)
	}
}

func TestNewPanicsOnNilArguments(t *testing.T) {
	cfg := presetConfig(t)
	cases := map[string]func(){
		"nil config": func() { New(nil, &lockedBuffer{}) },
		"nil writer": func() { New(cfg, nil) },
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("New did not panic")
				}
			}()
			f()
		})
	}
}

func TestBreachLinePerEscalation(t *testing.T) {
	// Escalation runs the actions of every level in (From, To], in order, so a
	// jump from ok to a higher level runs the lower levels' actions too.
	cases := []struct {
		to      config.LevelName
		prio    int
		actions string
	}{
		{config.LevelWarn, 4, "none"},
		{config.LevelThrottle, 3, "gpu_power_limit"},
		{config.LevelLockClocks, 3, "gpu_power_limit,gpu_power_limit,gpu_clock_lock"},
		{config.LevelPause, 2, "gpu_power_limit,gpu_power_limit,gpu_clock_lock,proxmox_freeze,proxmox_stop"},
	}
	for _, c := range cases {
		t.Run(string(c.to), func(t *testing.T) {
			var out lockedBuffer
			j := New(presetConfig(t), &out)
			j.Record(escalation(c.to))
			closeJournal(t, j)

			lines := outputLines(out.String())
			if len(lines) != 1 {
				t.Fatalf("got %d lines, want 1: %q", len(lines), lines)
			}
			checkLine(t, lines[0], c.prio, map[string]string{
				"msg":       "breach",
				"direction": "escalate",
				"from":      "ok",
				"to":        string(c.to),
				"metric":    "gpu.pin_current_max",
				"value":     "9.1",
				"rule":      "gpu.pin_current_max>9.0/2s",
				"actions":   c.actions,
			})
		})
	}
}

func TestRecoveryLinePerStepDown(t *testing.T) {
	var out lockedBuffer
	j := New(presetConfig(t), &out)
	j.Record(policy.LevelChanged{
		At:        time.Unix(200, 0),
		From:      config.LevelThrottle,
		To:        config.LevelWarn,
		Direction: policy.Recover,
		Metric:    "gpu.pin_current_max",
		Value:     7.5,
	})
	closeJournal(t, j)

	lines := outputLines(out.String())
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1: %q", len(lines), lines)
	}
	checkLine(t, lines[0], 4, map[string]string{
		"msg":       "recovery",
		"direction": "recover",
		"from":      "throttle",
		"to":        "warn",
		"metric":    "gpu.pin_current_max",
		"value":     "7.5",
		"actions":   "gpu_power_limit",
	})
	if _, ok := parseFields(t, lines[0])["rule"]; ok {
		t.Errorf("recovery line has a rule field: %q", lines[0])
	}
}

func TestRecoveryRevertsHighestLevelFirst(t *testing.T) {
	var out lockedBuffer
	j := New(presetConfig(t), &out)
	j.Record(policy.LevelChanged{
		At: time.Unix(200, 0), From: config.LevelPause, To: config.LevelThrottle, Direction: policy.Recover,
	})
	closeJournal(t, j)

	lines := outputLines(out.String())
	// The levels in (throttle, pause] are lock_clocks and pause. Their run order
	// is gpu_power_limit, gpu_clock_lock, proxmox_freeze, proxmox_stop; revert
	// order is the reverse of that.
	checkLine(t, lines[0], 3, map[string]string{
		"msg":     "recovery",
		"to":      "throttle",
		"actions": "proxmox_stop,proxmox_freeze,gpu_clock_lock,gpu_power_limit",
	})
}

func TestStepToOkGivesOneRecoveryLine(t *testing.T) {
	var out lockedBuffer
	j := New(presetConfig(t), &out)
	j.Record(policy.LevelChanged{
		At: time.Unix(300, 0), From: config.LevelWarn, To: policy.LevelOK, Direction: policy.Recover,
	})
	j.Record(policy.Recovered{At: time.Unix(300, 0)})
	closeJournal(t, j)

	lines := outputLines(out.String())
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1: %q", len(lines), lines)
	}
	checkLine(t, lines[0], 6, map[string]string{"msg": "recovery", "direction": "recover", "to": "ok", "actions": "none"})
}

func TestPoweroffLines(t *testing.T) {
	var out lockedBuffer
	j := New(presetConfig(t), &out)
	j.Record(policy.PoweroffStart{
		At:        time.Unix(400, 0),
		Countdown: 60 * time.Second,
		HardTrip:  false,
		Armed:     false,
		Rule:      policy.RuleRef{Metric: "gpu.pin_current_max", Above: 9.5, For: 15 * time.Second, Level: config.LevelPoweroff},
	})
	j.Record(policy.PoweroffAbort{At: time.Unix(410, 0), Reason: policy.ReasonCancelled})
	closeJournal(t, j)

	lines := outputLines(out.String())
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %q", len(lines), lines)
	}
	checkLine(t, lines[0], 1, map[string]string{
		"msg":       "poweroff_start",
		"countdown": "60s",
		"hard_trip": "false",
		"armed":     "false",
		"rule":      "gpu.pin_current_max>9.5/15s",
	})
	checkLine(t, lines[1], 5, map[string]string{"msg": "poweroff_abort", "reason": "cancelled"})
}

func TestLatchAndSignalLines(t *testing.T) {
	var out lockedBuffer
	j := New(presetConfig(t), &out)
	j.Record(policy.Latched{At: time.Unix(500, 0), Trips: 3, Window: 24 * time.Hour})
	j.Record(policy.LatchCleared{At: time.Unix(501, 0)})
	j.Record(policy.SignalLost{At: time.Unix(502, 0), Metrics: []string{"gpu.pin_current_max", "gpu.power"}})
	j.Record(policy.SignalRestored{At: time.Unix(503, 0), Metrics: []string{"gpu.pin_current_max"}})
	closeJournal(t, j)

	lines := outputLines(out.String())
	if len(lines) != 4 {
		t.Fatalf("got %d lines, want 4: %q", len(lines), lines)
	}
	checkLine(t, lines[0], 2, map[string]string{"msg": "latched", "trips": "3", "window": "86400s"})
	checkLine(t, lines[1], 5, map[string]string{"msg": "latch_cleared"})
	checkLine(t, lines[2], 4, map[string]string{"msg": "signal_lost", "metric": "gpu.pin_current_max,gpu.power"})
	checkLine(t, lines[3], 6, map[string]string{"msg": "signal_restored", "metric": "gpu.pin_current_max"})
}

func TestActionFailedLine(t *testing.T) {
	var out lockedBuffer
	j := New(presetConfig(t), &out)
	j.ActionFailed(ActionFailed{
		At:     time.Unix(600, 0),
		Level:  config.LevelPause,
		Action: "proxmox_stop",
		Phase:  "apply",
		Kind:   "timeout",
	})
	closeJournal(t, j)

	lines := outputLines(out.String())
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1: %q", len(lines), lines)
	}
	checkLine(t, lines[0], 2, map[string]string{
		"msg":    "action_failed",
		"action": "proxmox_stop",
		"phase":  "apply",
		"kind":   "timeout",
	})
}

func TestActionFailedWithoutKindSaysOther(t *testing.T) {
	var out lockedBuffer
	j := New(presetConfig(t), &out)
	j.ActionFailed(ActionFailed{Level: config.LevelThrottle, Action: "gpu_power_limit", Phase: "revert"})
	closeJournal(t, j)

	checkLine(t, outputLines(out.String())[0], 3, map[string]string{"kind": "other"})
}

// TestNoSecretInLines checks that a secret in the environment, named by a
// plugin block's token_env, reaches no line, and that every line carries only
// whitelisted fields.
func TestNoSecretInLines(t *testing.T) {
	t.Setenv("TG_TOKEN", "s3cret-value")

	var out lockedBuffer
	j := New(presetConfig(t), &out)
	j.Record(escalation(config.LevelPause))
	j.ActionFailed(ActionFailed{Level: config.LevelPause, Action: "telegram", Phase: "apply", Kind: "auth"})
	j.Record(policy.PoweroffStart{At: time.Unix(700, 0), Countdown: 60 * time.Second})
	closeJournal(t, j)

	text := out.String()
	for _, banned := range []string{"s3cret-value", "TG_TOKEN"} {
		if strings.Contains(text, banned) {
			t.Errorf("output contains %q:\n%s", banned, text)
		}
	}
	lines := outputLines(text)
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3: %q", len(lines), lines)
	}
	for _, line := range lines {
		_, fields := parseLine(t, line)
		checkWhitelist(t, line, fields)
	}
}

func TestRecordNeverBlocks(t *testing.T) {
	w := &gatedWriter{gate: make(chan struct{}), entered: make(chan struct{})}
	j := New(presetConfig(t), w)

	// The first event is taken by the writer, which then blocks in Write.
	j.Record(escalation(config.LevelThrottle))
	<-w.entered

	const n = 1000
	var worst time.Duration
	for i := 0; i < n; i++ {
		start := time.Now()
		j.Record(escalation(config.LevelThrottle))
		if d := time.Since(start); d > worst {
			worst = d
		}
	}
	if worst > 10*time.Millisecond {
		t.Errorf("slowest Record took %v, want at most 10ms", worst)
	}
	if got, want := j.dropped.Load(), int64(n-queueSize); got != want {
		t.Errorf("dropped = %d, want %d", got, want)
	}

	close(w.gate)
	closeJournal(t, j)

	lines := outputLines(w.out.String())
	// The line taken before the block comes first; the drop count follows it,
	// before the queued lines.
	if len(lines) != 1+1+queueSize {
		t.Fatalf("got %d lines, want %d", len(lines), 1+1+queueSize)
	}
	checkLine(t, lines[1], 4, map[string]string{"msg": "journal_dropped", "count": strconv.Itoa(n - queueSize)})
	checkLine(t, lines[2], 3, map[string]string{"msg": "breach", "to": "throttle"})
}

func TestFailedWriteDoesNotStopJournal(t *testing.T) {
	out := &lockedBuffer{failN: 1}
	j := New(presetConfig(t), out)
	j.Record(policy.PoweroffAbort{At: time.Unix(800, 0), Reason: policy.ReasonCancelled})
	j.Record(policy.LatchCleared{At: time.Unix(801, 0)})
	closeJournal(t, j)

	if got := j.writeErrs.Load(); got != 1 {
		t.Errorf("writeErrs = %d, want 1", got)
	}
	lines := outputLines(out.String())
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1: %q", len(lines), lines)
	}
	checkLine(t, lines[0], 5, map[string]string{"msg": "latch_cleared"})
}

func TestRecordAfterCloseIsDropped(t *testing.T) {
	var out lockedBuffer
	j := New(presetConfig(t), &out)
	closeJournal(t, j)
	j.Record(policy.LatchCleared{At: time.Unix(900, 0)})
	j.ActionFailed(ActionFailed{Level: config.LevelWarn, Action: "x", Phase: "apply", Kind: "other"})

	if out.String() != "" {
		t.Errorf("output after Close = %q, want none", out.String())
	}
}

// TestRecordRacingCloseIsWrittenOrCounted runs Record from several goroutines
// while Close runs. Every Record must end up either written or counted in the
// dropped counter: the lines written, plus the drops reported in journal_dropped
// lines, plus the drops still held, equal the number of Records.
func TestRecordRacingCloseIsWrittenOrCounted(t *testing.T) {
	const writers, perWriter = 8, 500
	for round := 0; round < 20; round++ {
		var out lockedBuffer
		j := New(presetConfig(t), &out)

		start := make(chan struct{})
		var wg sync.WaitGroup
		for w := 0; w < writers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for i := 0; i < perWriter; i++ {
					j.Record(policy.LatchCleared{At: time.Unix(1000, 0)})
				}
			}()
		}
		close(start)
		closeJournal(t, j)
		wg.Wait()

		written, reported := 0, 0
		var lines []string
		if s := out.String(); s != "" {
			lines = outputLines(s)
		}
		for _, line := range lines {
			_, fields := parseLine(t, line)
			if fields["msg"] != "journal_dropped" {
				written++
				continue
			}
			n, err := strconv.Atoi(fields["count"])
			if err != nil {
				t.Fatalf("bad journal_dropped count in %q: %v", line, err)
			}
			reported += n
		}
		held := int(j.dropped.Load())
		if got, want := written+reported+held, writers*perWriter; got != want {
			t.Fatalf("round %d: written %d + reported drops %d + held drops %d = %d, want %d",
				round, written, reported, held, got, want)
		}
	}
}

func TestRecordIgnoresEventsWithoutLine(t *testing.T) {
	var out lockedBuffer
	j := New(presetConfig(t), &out)
	j.Record(policy.Recovered{At: time.Unix(1, 0)})
	closeJournal(t, j)

	if out.String() != "" {
		t.Errorf("output = %q, want none", out.String())
	}
}

func TestCloseHonorsContext(t *testing.T) {
	w := &gatedWriter{gate: make(chan struct{}), entered: make(chan struct{})}
	j := New(presetConfig(t), w)
	j.Record(policy.LatchCleared{At: time.Unix(1, 0)})
	<-w.entered

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := j.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Close with a done context = %v, want context.Canceled", err)
	}
	close(w.gate)
}

func TestFormatHelpers(t *testing.T) {
	floats := map[float64]string{9: "9.0", 9.2: "9.2", 8.5: "8.5", 0: "0.0"}
	for in, want := range floats {
		if got := floatText(in); got != want {
			t.Errorf("floatText(%v) = %q, want %q", in, got, want)
		}
	}
	durs := map[time.Duration]string{
		60 * time.Second:        "60s",
		2 * time.Second:         "2s",
		1500 * time.Millisecond: "1.5s",
		0:                       "0s",
	}
	for in, want := range durs {
		if got := durText(in); got != want {
			t.Errorf("durText(%v) = %q, want %q", in, got, want)
		}
	}
	if got := actionsText(nil); got != "none" {
		t.Errorf("actionsText(nil) = %q, want none", got)
	}
}

// parseFields returns the fields of a line, failing the test if it is malformed.
func parseFields(t *testing.T, line string) map[string]string {
	t.Helper()
	_, fields := parseLine(t, line)
	return fields
}
