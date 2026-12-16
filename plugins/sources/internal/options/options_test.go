package options_test

import (
	"strings"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/plugins/sources/internal/options"
)

type opts struct {
	Name string `yaml:"name"`
}

func TestOptions_Decode(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{"nil-like empty", "", "", false},
		{"blank", "  \n", "", false},
		{"comment only", "# nothing\n", "", false},
		{"valid", "name: x\n", "x", false},
		{"unknown field", "bogus: x\n", "", true},
		{"bad yaml", "name: [", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var o opts
			var raw []byte
			if tt.raw != "" {
				raw = []byte(tt.raw)
			}
			err := options.Decode(raw, &o)
			if (err != nil) != tt.wantErr || o.Name != tt.want {
				t.Fatalf("got %+v, %v", o, err)
			}
		})
	}
}

func TestOptions_ErrorDoesNotEchoValues(t *testing.T) {
	var o opts
	err := options.Decode([]byte("name: [\nsecretvalue: hunter2\n"), &o)
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("got %v", err)
	}
}

func TestOptions_Budget(t *testing.T) {
	if err := options.Budget(0); err != nil {
		t.Error(err)
	}
	if err := options.Budget(time.Second); err != nil {
		t.Error(err)
	}
	if err := options.Budget(-1); err == nil {
		t.Error("negative budget accepted")
	}
}
