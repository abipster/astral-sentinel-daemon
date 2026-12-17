package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// minimal is the smallest valid file.
const minimal = `version: 1
sources: [astral_hwmon]
rules:
  - {metric: gpu.pin_current_max, above: 9.0, for: 2s, level: throttle}
`

func parseString(t *testing.T, s string) (*Config, error) {
	t.Helper()
	return Parse(strings.NewReader(s))
}

func parseFile(t *testing.T, name string) (*Config, error) {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	return Parse(f)
}

// paths returns the field paths of the problems in err.
func paths(t *testing.T, err error) []string {
	t.Helper()
	var list Errors
	if !errors.As(err, &list) {
		t.Fatalf("error %v (%T) is not an Errors", err, err)
	}
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = e.Path
	}
	return out
}

// wantPath fails unless err is an Errors that holds a problem at path.
func wantPath(t *testing.T, err error, path string) {
	t.Helper()
	if err == nil {
		t.Fatalf("got no error, want one at %q", path)
	}
	if got := paths(t, err); !slices.Contains(got, path) {
		t.Fatalf("error paths = %q, want %q\nerror:\n%v", got, path, err)
	}
	if !strings.Contains(err.Error(), path+": ") {
		t.Fatalf("error text does not show the path %q:\n%v", path, err)
	}
}

func TestVersion(t *testing.T) {
	body := strings.TrimPrefix(minimal, "version: 1\n")
	tests := []struct {
		name    string
		version string // the version line, or "" for none
		wantErr bool
	}{
		{name: "missing", version: "", wantErr: true},
		{name: "zero", version: "version: 0\n", wantErr: true},
		{name: "two", version: "version: 2\n", wantErr: true},
		{name: "string", version: "version: \"1\"\n", wantErr: true},
		{name: "float", version: "version: 1.0\n", wantErr: true},
		{name: "null", version: "version:\n", wantErr: true},
		{name: "one", version: "version: 1\n", wantErr: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := parseString(t, tt.version+body)
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("Parse: %v", err)
				}
				if cfg.Version != 1 {
					t.Fatalf("Version = %d, want 1", cfg.Version)
				}
				return
			}
			wantPath(t, err, "version")
			if got := paths(t, err); len(got) != 1 {
				t.Errorf("want only the version error, got %q", got)
			}
		})
	}
}

func TestUnknownFields(t *testing.T) {
	tests := []struct {
		file string
		path string
	}{
		{file: "unknown_top.yaml", path: "thresholds"},
		{file: "unknown_rule.yaml", path: "rules[1].delay"},
		{file: "unknown_level.yaml", path: "levels.throttle.notify"},
		{file: "unknown_targets.yaml", path: "targets.only"},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			_, err := parseFile(t, tt.file)
			wantPath(t, err, tt.path)
			if !strings.Contains(err.Error(), "unknown field") {
				t.Errorf("error does not say unknown field:\n%v", err)
			}
		})
	}
}

func TestDecodeErrors(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		path string
	}{
		{name: "duration without unit", path: "rules[0].for", yaml: `version: 1
sources: [a]
rules: [{metric: m, above: 9, for: 2, level: throttle}]`},
		{name: "duration not parsable", path: "settings.latch.window", yaml: minimal + `settings: {latch: {window: one day}}`},
		{name: "threshold as string", path: "rules[0].above", yaml: `version: 1
sources: [a]
rules: [{metric: m, above: "9", for: 2s, level: throttle}]`},
		{name: "bool as yes", path: "settings.poweroff.armed", yaml: minimal + `settings: {poweroff: {armed: "yes"}}`},
		{name: "int as float", path: "settings.latch.trips", yaml: minimal + `settings: {latch: {trips: 2.5}}`},
		{name: "target id as string", path: "targets.include[0].id", yaml: minimal + `targets: {include: [{type: vm, id: "101"}]}`},
		{name: "metric as number", path: "rules[0].metric", yaml: `version: 1
sources: [a]
rules: [{metric: 5, above: 9, for: 2s, level: throttle}]`},
		{name: "sources not a list", path: "sources", yaml: `version: 1
sources: astral_hwmon
rules: [{metric: m, above: 9, for: 2s, level: throttle}]`},
		{name: "duplicate key", path: "rules[0].above", yaml: `version: 1
sources: [a]
rules: [{metric: m, above: 9, above: 8, for: 2s, level: throttle}]`},
		{name: "unknown level key", path: "levels.meltdown", yaml: minimal + `levels: {meltdown: {actions: []}}`},
		{name: "action without type", path: "levels.throttle.actions[0].type", yaml: minimal + `levels: {throttle: {actions: [{percent: 70}]}}`},
		{name: "output type not a string", path: "outputs[0].type", yaml: minimal + `outputs: [{type: [a]}]`},
		{name: "output not a mapping", path: "outputs[0]", yaml: minimal + `outputs: [prometheus]`},
		{name: "missing value", path: "rules[0].metric", yaml: `version: 1
sources: [a]
rules: [{metric: , above: 9, for: 2s, level: throttle}]`},
		{name: "rule without above", path: "rules[0].above", yaml: `version: 1
sources: [a]
rules: [{metric: m, for: 1s, level: poweroff}]`},
		{name: "rule without for", path: "rules[0].for", yaml: `version: 1
sources: [a]
rules: [{metric: m, above: 9, level: throttle}]`},
		{name: "condition without above", path: "rules[0].and[0].above", yaml: `version: 1
sources: [a]
rules: [{metric: m, above: 9, for: 1s, level: throttle, and: [{metric: gpu.power}]}]`},
		{name: "target without id", path: "targets.include[0].id", yaml: minimal + `targets: {include: [{type: vm}]}`},
		{name: "null and", path: "rules[0].and", yaml: `version: 1
sources: [a]
rules: [{metric: m, above: 9, for: 1s, level: throttle, and: null}]`},
		{name: "null levels", path: "levels", yaml: minimal + "levels:\n"},
		{name: "null settings", path: "settings", yaml: minimal + "settings: ~\n"},
		{name: "null output", path: "outputs[0]", yaml: minimal + "outputs: [~]\n"},
		{name: "duplicate key nested in a plugin block", path: "outputs[0].auth.user", yaml: minimal + `outputs:
  - type: demo
    auth:
      user: a
      user: b
`},
		{name: "alias cycle in a plugin block", path: "outputs[0].loop", yaml: minimal + `outputs:
  - &a {type: demo, loop: *a}
`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseString(t, tt.yaml)
			wantPath(t, err, tt.path)
		})
	}
}

func TestParseWholeFile(t *testing.T) {
	tests := []struct {
		name string
		yaml string
	}{
		{name: "empty", yaml: ""},
		{name: "not a mapping", yaml: "- version: 1\n"},
		{name: "syntax error", yaml: "version: 1\nrules: [\n"},
		{name: "two documents", yaml: minimal + "---\n" + minimal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseString(t, tt.yaml); err == nil {
				t.Fatal("got no error")
			}
		})
	}
}

func TestParseValid(t *testing.T) {
	cfg, err := parseFile(t, "valid.yaml")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := &Config{
		Version: 1,
		Sources: []RawBlock{{Type: "astral_hwmon"}, {Type: "nvml"}},
		Rules: []Rule{
			{Metric: "gpu.pin_current_max", Above: 9.0, For: 2 * time.Second, Level: LevelThrottle},
			{Metric: "gpu.pin_current_max", Above: 9.5, For: 5 * time.Second, AtLevel: LevelThrottle, Level: LevelLockClocks},
		},
		Targets:  Targets{Include: []Target{{Type: TargetLXC, ID: 101}}},
		Settings: DefaultSettings(),
	}
	want.Settings.Poweroff.Countdown = 30 * time.Second

	// Compare the plugin blocks separately: their raw bytes are YAML.
	gotLevels, gotOutputs := cfg.Levels, cfg.Outputs
	cfg.Levels, cfg.Outputs = nil, nil
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("Parse =\n%+v\nwant\n%+v", cfg, want)
	}
	if len(gotLevels) != 1 || gotLevels[0].Name != LevelThrottle || len(gotLevels[0].Actions) != 1 ||
		gotLevels[0].Actions[0].Type != "gpu_power_limit" {
		t.Errorf("Levels = %+v", gotLevels)
	}
	if len(gotOutputs) != 1 || gotOutputs[0].Type != "telegram" {
		t.Errorf("Outputs = %+v", gotOutputs)
	}
}

func TestSettingsDefaults(t *testing.T) {
	cfg, err := parseString(t, minimal+"settings: {latch: {trips: 5}, poweroff: {armed: true}}\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := DefaultSettings()
	want.Latch.Trips = 5
	want.Poweroff.Armed = true
	if cfg.Settings != want {
		t.Errorf("Settings = %+v, want %+v", cfg.Settings, want)
	}

	d := DefaultSettings()
	if d.Poweroff.Armed || d.Poweroff.Countdown != 60*time.Second || d.Poweroff.HardTripCountdown != 10*time.Second ||
		d.Poweroff.CancelHoldoff != 10*time.Minute || d.Recovery.Window != 60*time.Second ||
		d.Latch.Trips != 3 || d.Latch.Window != 24*time.Hour {
		t.Errorf("DefaultSettings = %+v, not the documented defaults", d)
	}
}

func TestLevelsInFixedOrder(t *testing.T) {
	cfg, err := parseString(t, minimal+`levels:
  poweroff: {actions: [{type: host_poweroff}]}
  warn: {actions: []}
  pause: {actions: [{type: proxmox_freeze}]}
`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	var got []LevelName
	for _, l := range cfg.Levels {
		got = append(got, l.Name)
	}
	want := []LevelName{LevelWarn, LevelPause, LevelPoweroff}
	if !slices.Equal(got, want) {
		t.Errorf("level order = %v, want %v", got, want)
	}
	if _, ok := cfg.Levels.Get(LevelThrottle); ok {
		t.Error("Get(throttle) found a level that is not in the file")
	}
}

func TestPluginBlocksStayOpaque(t *testing.T) {
	cfg, err := parseString(t, minimal+`plugin_defaults: &kuma {interval: 30s}
`)
	if err == nil {
		t.Fatalf("an unknown top-level key holding an anchor parsed: %+v", cfg)
	}

	cfg, err = parseString(t, minimal+`outputs:
  - {type: some_future_plugin, color: blue, nested: {deep: [1, 2]}}
levels:
  throttle:
    actions:
      - &limit {type: gpu_power_limit, percent: 70}
  lock_clocks:
    actions:
      - *limit
`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	out := cfg.Outputs[0]
	if out.Type != "some_future_plugin" {
		t.Errorf("Type = %q", out.Type)
	}
	for _, s := range []string{"type: some_future_plugin", "color: blue", "deep:"} {
		if !bytes.Contains(out.Raw, []byte(s)) {
			t.Errorf("Raw does not keep %q:\n%s", s, out.Raw)
		}
	}
	lc, _ := cfg.Levels.Get(LevelLockClocks)
	if got := string(lc.Actions[0].Raw); !strings.Contains(got, "percent: 70") || strings.Contains(got, "*") {
		t.Errorf("an alias was not expanded in the raw block:\n%s", got)
	}
}

// valid returns a valid Config built in Go, as the control API would hand
// one to Validate.
func valid() *Config {
	return &Config{
		Version: 1,
		Sources: []RawBlock{{Type: "astral_hwmon"}},
		Rules: []Rule{
			{Metric: "gpu.pin_current_max", Above: 9.0, For: 2 * time.Second, Level: LevelThrottle},
		},
		Levels: Levels{
			{Name: LevelThrottle, Actions: []RawBlock{block("gpu_power_limit", "percent: 70")}},
		},
		Outputs:  []RawBlock{block("telegram", "token_env: TG_TOKEN")},
		Targets:  Targets{Include: []Target{{Type: TargetVM, ID: 100}}},
		Settings: DefaultSettings(),
	}
}

func block(typ, rest string) RawBlock {
	return RawBlock{Type: typ, Raw: []byte(fmt.Sprintf("type: %s\n%s\n", typ, rest))}
}

func TestValidate(t *testing.T) {
	if err := Validate(valid()); err != nil {
		t.Fatalf("Validate(valid) = %v", err)
	}
	inf := 1 / zero()
	tests := []struct {
		name   string
		change func(c *Config)
		path   string
	}{
		{"version", func(c *Config) { c.Version = 2 }, "version"},
		{"no sources", func(c *Config) { c.Sources = nil }, "sources"},
		{"empty source", func(c *Config) { c.Sources = []RawBlock{{}} }, "sources[0]"},
		{"duplicate source", func(c *Config) { c.Sources = []RawBlock{{Type: "nvml"}, {Type: "nvml"}} }, "sources[1]"},
		{"no rules", func(c *Config) { c.Rules = nil }, "rules"},
		{"rule without metric", func(c *Config) { c.Rules[0].Metric = "" }, "rules[0].metric"},
		{"rule threshold infinite", func(c *Config) { c.Rules[0].Above = inf }, "rules[0].above"},
		{"rule dwell zero", func(c *Config) { c.Rules[0].For = 0 }, "rules[0].for"},
		{"rule dwell negative", func(c *Config) { c.Rules[0].For = -time.Second }, "rules[0].for"},
		{"rule without level", func(c *Config) { c.Rules[0].Level = "" }, "rules[0].level"},
		{"rule names a missing level", func(c *Config) { c.Rules[0].Level = "meltdown" }, "rules[0].level"},
		{"rule names ok", func(c *Config) { c.Rules[0].Level = "ok" }, "rules[0].level"},
		{"at_level unknown", func(c *Config) { c.Rules[0].AtLevel = "meltdown" }, "rules[0].at_level"},
		{"at_level not lower", func(c *Config) { c.Rules[0].AtLevel = LevelPause }, "rules[0].at_level"},
		{"at_level same", func(c *Config) { c.Rules[0].AtLevel = LevelThrottle }, "rules[0].at_level"},
		{"and without metric", func(c *Config) { c.Rules[0].And = []Condition{{Above: 1}} }, "rules[0].and[0].metric"},
		{"hard trip below poweroff", func(c *Config) { c.Rules[0].HardTrip = true }, "rules[0].hard_trip"},
		{"unknown level", func(c *Config) { c.Levels[0].Name = "meltdown" }, "levels[0]"},
		{"duplicate level", func(c *Config) { c.Levels = append(c.Levels, Level{Name: LevelThrottle}) }, "levels.throttle"},
		{"levels out of order", func(c *Config) { c.Levels = Levels{{Name: LevelPause}, {Name: LevelWarn}} }, "levels.warn"},
		{"action without type", func(c *Config) { c.Levels[0].Actions[0].Type = "" }, "levels.throttle.actions[0].type"},
		{"action raw type differs", func(c *Config) { c.Levels[0].Actions[0].Type = "gpu_clock_lock" }, "levels.throttle.actions[0]"},
		{"output env not a name", func(c *Config) { c.Outputs[0] = block("telegram", "token_env: 'abc:def'") }, "outputs[0].token_env"},
		{"output env not a string", func(c *Config) { c.Outputs[0] = block("telegram", "token_env: [A]") }, "outputs[0].token_env"},
		{"action env not a name", func(c *Config) { c.Levels[0].Actions[0] = block("gpu_power_limit", "url_env: ''") }, "levels.throttle.actions[0].url_env"},
		{"target type", func(c *Config) { c.Targets.Include[0].Type = "ct" }, "targets.include[0].type"},
		{"target id zero", func(c *Config) { c.Targets.Include[0].ID = 0 }, "targets.include[0].id"},
		{"duplicate target", func(c *Config) { c.Targets.Include = append(c.Targets.Include, c.Targets.Include[0]) }, "targets.include[1]"},
		{"target in include and exclude", func(c *Config) { c.Targets.Exclude = c.Targets.Include }, "targets.exclude[0]"},
		{"recovery metric", func(c *Config) { c.Settings.Recovery.Metric = "" }, "settings.recovery.metric"},
		{"recovery below", func(c *Config) { c.Settings.Recovery.Below = inf }, "settings.recovery.below"},
		{"recovery window", func(c *Config) { c.Settings.Recovery.Window = 0 }, "settings.recovery.window"},
		{"latch trips", func(c *Config) { c.Settings.Latch.Trips = 0 }, "settings.latch.trips"},
		{"latch window", func(c *Config) { c.Settings.Latch.Window = 0 }, "settings.latch.window"},
		{"countdown", func(c *Config) { c.Settings.Poweroff.Countdown = 0 }, "settings.poweroff.countdown"},
		{"hard trip countdown", func(c *Config) { c.Settings.Poweroff.HardTripCountdown = -1 }, "settings.poweroff.hard_trip_countdown"},
		{"cancel holdoff", func(c *Config) { c.Settings.Poweroff.CancelHoldoff = 0 }, "settings.poweroff.cancel_holdoff"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := valid()
			tt.change(c)
			wantPath(t, Validate(c), tt.path)
		})
	}

	t.Run("type through an alias", func(t *testing.T) {
		c := valid()
		c.Outputs[0] = RawBlock{Type: "demo", Raw: []byte("name: &p demo\ntype: *p\n")}
		if err := Validate(c); err != nil {
			t.Fatalf("Validate = %v", err)
		}
		if _, err := parseString(t, minimal+"outputs: [{name: &p demo, type: *p}]\n"); err != nil {
			t.Fatalf("Parse = %v", err)
		}
	})

	t.Run("nil", func(t *testing.T) {
		if Validate(nil) == nil {
			t.Fatal("Validate(nil) = nil")
		}
	})
}

func zero() float64 { return 0 }

// TestValidateSameAsParse checks that a candidate config handed straight to
// Validate (the control API path) fails with the same problem as the same
// config loaded from a file.
func TestValidateSameAsParse(t *testing.T) {
	_, fileErr := parseString(t, `version: 1
sources: [astral_hwmon]
rules:
  - {metric: gpu.pin_current_max, above: 9.0, for: 2s, level: throttle, at_level: pause}
`)
	c := valid()
	c.Rules[0].AtLevel = LevelPause
	apiErr := Validate(c)
	if fileErr == nil || apiErr == nil {
		t.Fatalf("file error = %v, API error = %v, want both", fileErr, apiErr)
	}
	// Same problems; only the file error knows the line.
	var fileList, apiList Errors
	errors.As(fileErr, &fileList)
	errors.As(apiErr, &apiList)
	if len(fileList) != len(apiList) {
		t.Fatalf("file error:\n%v\nAPI error:\n%v", fileErr, apiErr)
	}
	for i := range fileList {
		if fileList[i].Path != apiList[i].Path || fileList[i].Message != apiList[i].Message {
			t.Errorf("file error:\n%v\nAPI error:\n%v", fileErr, apiErr)
		}
		if fileList[i].Line != 4 {
			t.Errorf("file error line = %d, want 4", fileList[i].Line)
		}
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	// invalid.yaml has a decode problem (rules[0]) and a semantic one
	// (rules[1]): both are reported, in file order, with their lines.
	_, err := parseFile(t, "invalid.yaml")
	want := "rules[0].abov: unknown field (line 5)\n" +
		"rules[0].above: required (line 5)\n" +
		"rules[1].level: unknown level \"meltdown\", the levels are warn, throttle, lock_clocks, pause, poweroff (line 6)"
	if err == nil || err.Error() != want {
		t.Errorf("error =\n%v\nwant\n%s", err, want)
	}

	// A field that failed to decode is reported once, not again by Validate.
	_, err = parseString(t, `version: 1
sources: [a]
rules: [{metric: m, above: 9, for: soon, level: throttle}]`)
	if got := paths(t, err); !slices.Equal(got, []string{"rules[0].for"}) {
		t.Errorf("paths = %q, want only rules[0].for\n%v", got, err)
	}

	c := valid()
	c.Rules[0].For = 0
	c.Settings.Latch.Trips = 0
	got := paths(t, Validate(c))
	if want := []string{"rules[0].for", "settings.latch.trips"}; !slices.Equal(got, want) {
		t.Errorf("paths = %q, want %q", got, want)
	}
}

func TestAliasExpansionIsCapped(t *testing.T) {
	// Each level is ten copies of the one before: 10^9 values if expanded.
	var b strings.Builder
	b.WriteString(minimal + "outputs:\n  - type: demo\n    l0: &l0 [x, x, x, x, x, x, x, x, x, x]\n")
	for i := 1; i <= 8; i++ {
		fmt.Fprintf(&b, "    l%d: &l%d [*l%d, *l%d, *l%d, *l%d, *l%d, *l%d, *l%d, *l%d, *l%d, *l%d]\n",
			i, i, i-1, i-1, i-1, i-1, i-1, i-1, i-1, i-1, i-1, i-1)
	}
	start := time.Now()
	_, err := parseString(t, b.String())
	if err == nil || !strings.Contains(err.Error(), "expands to more than") {
		t.Fatalf("error = %v, want the expansion cap", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Parse took %s", d)
	}
}

func TestManyDecodeErrorsStayFast(t *testing.T) {
	// Every source fails to decode and would also fail Validate: the
	// Validate errors must be dropped without comparing every pair.
	var b strings.Builder
	b.WriteString("version: 1\nrules: [{metric: m, above: 9, for: 1s, level: throttle}]\nsources: [")
	const n = 50_000
	for i := range n {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("1")
	}
	b.WriteString("]\n")
	start := time.Now()
	_, err := parseString(t, b.String())
	if got := len(paths(t, err)); got != n {
		t.Errorf("got %d errors, want %d (one per source)", got, n)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Parse took %s", d)
	}
}

func TestErrorShowsLine(t *testing.T) {
	_, err := parseFile(t, "unknown_rule.yaml")
	if !strings.Contains(err.Error(), "rules[1].delay: unknown field (line 5)") {
		t.Errorf("error = %q, want the path and line", err)
	}

	// Validate errors get the line of their field.
	_, err = parseString(t, minimal+`settings:
  latch:
    trips: 0
outputs:
  - type: demo
    auth: {token_env: "a b"}
`)
	for _, s := range []string{"settings.latch.trips: must be at least 1 (line 7)", "outputs[0].auth.token_env: must name an environment variable, such as TG_TOKEN (line 10)"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error =\n%v\nwant it to hold %q", err, s)
		}
	}
}
