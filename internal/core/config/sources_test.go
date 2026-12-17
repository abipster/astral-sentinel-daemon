package config

import (
	"strings"
	"testing"
)

const sourcesTail = "rules: [{metric: m, above: 9, for: 2s, level: throttle}]\n"

func TestSources_BareNameAndMapping(t *testing.T) {
	cfg, err := parseString(t, "version: 1\nsources: [hwmon, {type: pcidriver, device: x, budget: 1s}]\n"+sourcesTail)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Sources) != 2 {
		t.Fatalf("sources = %+v", cfg.Sources)
	}
	if b := cfg.Sources[0]; b.Type != "hwmon" || b.Raw != nil {
		t.Errorf("bare source = %+v, want Type hwmon and nil Raw", b)
	}
	b := cfg.Sources[1]
	if b.Type != "pcidriver" || !strings.Contains(string(b.Raw), "device: x") {
		t.Errorf("mapping source = %q %q", b.Type, b.Raw)
	}
}

func TestSources_DecodeErrors(t *testing.T) {
	tests := []struct {
		name, sources, path, msg string
	}{
		{"mapping without type", "[{device: x}]", "sources[0].type", "plugin name"},
		{"number", "[42]", "sources[0]", "source name"},
		{"list entry", "[[a]]", "sources[0]", "source name"},
		{"empty string", `[""]`, "sources[0]", "source name"},
		{"null entry", "[~]", "sources[0]", ""},
		{"duplicate key", "[{type: a, device: x, device: y}]", "sources[0].device", "duplicate key"},
		{"type not a string", "[{type: [a]}]", "sources[0].type", ""},
		{"alias cycle", "[&a {type: a, loop: *a}]", "sources[0].loop", "alias"},
		{"duplicate source", "[a, {type: a, device: x}]", "sources[1]", "duplicate"},
		{"bad env name", "[{type: a, token_env: 'a b'}]", "sources[0].token_env", "environment variable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseString(t, "version: 1\nsources: "+tt.sources+"\n"+sourcesTail)
			if err == nil {
				t.Fatal("no error")
			}
			wantPath(t, err, tt.path)
			if !strings.Contains(err.Error(), tt.msg) {
				t.Errorf("error = %v, want %q", err, tt.msg)
			}
		})
	}
}

func TestSources_SecretsAreChecked(t *testing.T) {
	cfg, err := parseString(t, "version: 1\nsources: [{type: a, auth: {token_env: SRC_TOKEN}}]\n"+sourcesTail)
	if err != nil {
		t.Fatal(err)
	}
	err = CheckSecrets(cfg, env(map[string]string{}))
	if err == nil || !strings.Contains(err.Error(), "sources[0].auth.token_env") || !strings.Contains(err.Error(), "SRC_TOKEN") {
		t.Fatalf("error = %v", err)
	}
	if err := CheckSecrets(cfg, env(map[string]string{"SRC_TOKEN": secretValue})); err != nil {
		t.Fatal(err)
	}
}
