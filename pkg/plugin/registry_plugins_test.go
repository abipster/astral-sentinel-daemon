package plugin_test

import (
	"context"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

type fakeOutput struct{ name string }

func (f *fakeOutput) Name() string                                { return f.name }
func (f *fakeOutput) Handle(context.Context, plugin.Event) error { return nil }
func (f *fakeOutput) Close() error                                { return nil }

// fakeAction keeps one value, to show the dry-run and restore contract.
type fakeAction struct{ value string }

func (f *fakeAction) Name() string { return "fake" }
func (f *fakeAction) Apply(_ context.Context, req plugin.Request) (plugin.Result, error) {
	if req.DryRun {
		return plugin.Result{Summary: "would set the value"}, nil
	}
	prior := plugin.State(f.value)
	f.value = "changed"
	return plugin.Result{Summary: "set the value", Saved: prior}, nil
}
func (f *fakeAction) Revert(_ context.Context, saved plugin.State) error {
	f.value = string(saved)
	return nil
}
func (f *fakeAction) Close() error { return nil }

var (
	_ plugin.Output = (*fakeOutput)(nil)
	_ plugin.Action = (*fakeAction)(nil)
)

func newFakeOutput(cfg plugin.OutputConfig, _ plugin.Env) (plugin.Output, error) {
	return &fakeOutput{name: cfg.Name}, nil
}

func newFakeAction(plugin.ActionConfig, plugin.Env) (plugin.Action, error) {
	return &fakeAction{value: "original"}, nil
}

// registerPlugins registers the fakes once per process (go test -count=N).
func registerPlugins(name string) {
	if _, ok := plugin.LookupOutput(name); !ok {
		plugin.RegisterOutput(name, newFakeOutput)
	}
	if _, ok := plugin.LookupAction(name); !ok {
		plugin.RegisterAction(name, newFakeAction)
	}
}

func TestRegistry_RegisterAndLookup(t *testing.T) {
	registerPlugins("fake-b")
	registerPlugins("fake-a")
	of, ok := plugin.LookupOutput("fake-a")
	if !ok {
		t.Fatal("output not found")
	}
	out, err := of(plugin.OutputConfig{Name: "fake-a"}, plugin.Env{})
	if err != nil || out.Name() != "fake-a" {
		t.Fatalf("output = %v, %v", out, err)
	}
	if _, ok := plugin.LookupAction("fake-a"); !ok {
		t.Fatal("action not found")
	}
	if _, ok := plugin.LookupOutput("missing"); ok {
		t.Error("found an output that is not registered")
	}
	if _, ok := plugin.LookupAction("missing"); ok {
		t.Error("found an action that is not registered")
	}
	for _, names := range [][]string{plugin.OutputNames(), plugin.ActionNames()} {
		if !sort.StringsAreSorted(names) {
			t.Errorf("names not sorted: %v", names)
		}
		if !contains(names, "fake-a") || !contains(names, "fake-b") {
			t.Errorf("names = %v", names)
		}
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestRegistry_BadRegistrationPanics(t *testing.T) {
	registerPlugins("fake-dup")
	tests := []struct {
		name string
		fn   func()
	}{
		{"output duplicate", func() { plugin.RegisterOutput("fake-dup", newFakeOutput) }},
		{"output empty name", func() { plugin.RegisterOutput("", newFakeOutput) }},
		{"output nil factory", func() { plugin.RegisterOutput("fake-nil", nil) }},
		{"action duplicate", func() { plugin.RegisterAction("fake-dup", newFakeAction) }},
		{"action empty name", func() { plugin.RegisterAction("", newFakeAction) }},
		{"action nil factory", func() { plugin.RegisterAction("fake-nil", nil) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("did not panic")
				}
			}()
			tt.fn()
		})
	}
	if _, ok := plugin.LookupOutput("fake-nil"); ok {
		t.Error("a nil factory was registered")
	}
}

func TestAction_DryRunAndRestore(t *testing.T) {
	a := &fakeAction{value: "original"}
	ctx := context.Background()

	res, err := a.Apply(ctx, plugin.Request{DryRun: true})
	if err != nil || res.Saved != nil || a.value != "original" {
		t.Fatalf("dry run changed something: %+v %v value=%q", res, err, a.value)
	}
	res, err = a.Apply(ctx, plugin.Request{})
	if err != nil || a.value != "changed" {
		t.Fatalf("apply = %+v %v value=%q", res, err, a.value)
	}
	if err := a.Revert(ctx, res.Saved); err != nil || a.value != "original" {
		t.Fatalf("revert = %v value=%q", err, a.value)
	}
}

func TestDecodeOptions(t *testing.T) {
	type opts struct {
		Listen string `yaml:"listen"`
		Nested struct {
			N int `yaml:"n"`
		} `yaml:"nested"`
	}
	tests := []struct {
		name    string
		raw     string
		want    opts
		wantErr string
	}{
		{name: "type only", raw: "type: x\n"},
		{name: "empty", raw: ""},
		{name: "options", raw: "type: x\nlisten: here\n", want: opts{Listen: "here"}},
		{name: "unknown key", raw: "type: x\nbogus: 1\n", wantErr: "bogus"},
		{name: "unknown nested key", raw: "type: x\nnested: {zzz: 1}\n", wantErr: "zzz"},
		{name: "not a mapping", raw: "- a\n", wantErr: "mapping"},
		{name: "bad yaml", raw: "a: [", wantErr: "not valid YAML"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got opts
			err := plugin.DecodeOptions([]byte(tt.raw), &got)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to mention %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}
