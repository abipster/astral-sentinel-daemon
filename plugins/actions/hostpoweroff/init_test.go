package hostpoweroff

import (
	"runtime"
	"strings"
	"testing"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

func build(t *testing.T, raw string) (plugin.Action, error) {
	t.Helper()
	f, ok := plugin.LookupAction("host_poweroff")
	if !ok {
		t.Fatal("host_poweroff is not registered")
	}
	// Building the action never runs a command; only Apply does.
	return f(plugin.ActionConfig{Name: "host_poweroff", Raw: []byte(raw)}, plugin.Env{})
}

func TestRegistered_BuildsWithDefaults(t *testing.T) {
	a, err := build(t, "type: host_poweroff\n")
	if runtime.GOOS != "linux" {
		if err == nil || !strings.Contains(err.Error(), "Linux only") {
			t.Fatalf("err = %v", err)
		}
		return
	}
	if err != nil || a.Name() != "host_poweroff" {
		t.Fatalf("a=%v err=%v", a, err)
	}
	if got := a.(*Action).opts.SyncTimeout; got != defaultSyncTimeout {
		t.Errorf("sync timeout = %v", got)
	}
}

func TestOptions_StrictAndValidated(t *testing.T) {
	tests := []struct{ name, raw, want string }{
		{"unknown key", "type: host_poweroff\ncommand: reboot\n", "command"},
		{"negative", "type: host_poweroff\nsync_timeout: -1s\n", "sync_timeout"},
		{"too long", "type: host_poweroff\nsync_timeout: 31s\n", "sync_timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := build(t, tt.raw)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want mention of %q", err, tt.want)
			}
		})
	}
	if runtime.GOOS != "linux" {
		return
	}
	a, err := build(t, "type: host_poweroff\nsync_timeout: 30s\n")
	if err != nil || a.(*Action).opts.SyncTimeout.Seconds() != 30 {
		t.Fatalf("a=%v err=%v", a, err)
	}
}

func TestOptions_Validate(t *testing.T) {
	if err := (Options{}).validate(); err == nil {
		t.Error("zero timeout must be invalid before defaults")
	}
	if err := (Options{}).withDefaults().validate(); err != nil {
		t.Errorf("defaults invalid: %v", err)
	}
}
