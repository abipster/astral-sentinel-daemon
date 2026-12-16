package config

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

const secretValue = "s3cr3t-value-that-must-not-leak"

// env returns a LookupFunc over a fixed set of variables.
func env(vars map[string]string) LookupFunc {
	return func(name string) (string, bool) {
		v, ok := vars[name]
		return v, ok
	}
}

func TestSecretsFromEnv(t *testing.T) {
	tests := []struct {
		name    string
		vars    map[string]string
		wantErr string
	}{
		{name: "set", vars: map[string]string{"AST_TEST_TOKEN": secretValue}},
		{name: "unset", vars: map[string]string{}, wantErr: "AST_TEST_TOKEN is not set"},
		{name: "empty", vars: map[string]string{"AST_TEST_TOKEN": ""}, wantErr: "AST_TEST_TOKEN is empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := parseFile(t, "valid.yaml")
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			err = CheckSecrets(cfg, env(tt.vars))
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("CheckSecrets: %v", err)
				}
			} else {
				wantPath(t, err, "outputs[0].token_env")
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %q, want %q", err, tt.wantErr)
				}
			}

			got, err := Secret(env(tt.vars), "AST_TEST_TOKEN")
			if tt.wantErr == "" && (err != nil || got != secretValue) {
				t.Fatalf("Secret = %q, %v; want the value from the environment", got, err)
			}
			if tt.wantErr != "" && err == nil {
				t.Fatalf("Secret = %q, want an error", got)
			}

			// The parsed config holds the variable name, never the value.
			dump := fmt.Sprintf("%#v", cfg)
			for _, b := range cfg.Outputs {
				dump += string(b.Raw)
			}
			if strings.Contains(dump, secretValue) {
				t.Fatal("the secret value is stored in the parsed config")
			}
			if !strings.Contains(dump, "AST_TEST_TOKEN") {
				t.Fatal("the variable name is missing from the parsed config")
			}
		})
	}
}

func TestSecretNeverInErrors(t *testing.T) {
	_, err := Secret(env(map[string]string{"X": ""}), "X")
	if err == nil {
		t.Fatal("want an error for an empty variable")
	}

	// A check that fails on one variable does not print another's value.
	cfg, err := parseString(t, minimal+`outputs:
  - {type: telegram, token_env: TG_TOKEN, chat_env: TG_CHAT}
`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	err = CheckSecrets(cfg, env(map[string]string{"TG_TOKEN": secretValue}))
	wantPath(t, err, "outputs[0].chat_env")
	if strings.Contains(err.Error(), secretValue) {
		t.Fatalf("error holds a secret value: %v", err)
	}

	var stdout, stderr bytes.Buffer
	Check("testdata/valid.yaml", env(map[string]string{"AST_TEST_TOKEN": secretValue}), &stdout, &stderr)
	if strings.Contains(stdout.String()+stderr.String(), secretValue) {
		t.Fatal("Check printed a secret value")
	}
}

func TestSecretWrittenInline(t *testing.T) {
	_, err := parseFile(t, "secret_inline.yaml")
	wantPath(t, err, "outputs[0].token_env")
	if strings.Contains(err.Error(), "not-a-variable-name") {
		t.Fatalf("error repeats the value that looks like a secret: %v", err)
	}

	// The same value with a tag that YAML cannot convert must not leak
	// through a decoder message either.
	for _, tag := range []string{"!!int", "!!float", "!!bool", "!!binary"} {
		t.Run(tag, func(t *testing.T) {
			_, err := parseString(t, minimal+"outputs:\n  - {type: telegram, token_env: "+tag+` "123456:not-a-variable-name"}`+"\n")
			if err == nil {
				t.Fatal("got no error")
			}
			if strings.Contains(err.Error(), "123456") {
				t.Fatalf("error repeats the value that looks like a secret: %v", err)
			}
		})
	}
}

func TestPluginBlockErrorsQuoteNoValue(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		path string
	}{
		{name: "output is a string", path: "outputs[0]", yaml: `outputs: ["123456:accidental-token"]`},
		{name: "outputs is a string", path: "outputs", yaml: `outputs: "123456:accidental-token"`},
		{name: "type is tagged", path: "outputs[0].type", yaml: `outputs: [{type: !!int "123456:accidental-token"}]`},
		{name: "type is a number", path: "outputs[0].type", yaml: `outputs: [{type: 123456}]`},
		{name: "action is a string", path: "levels.throttle.actions[0]", yaml: `levels: {throttle: {actions: ["123456:accidental-token"]}}`},
		{name: "actions is a string", path: "levels.throttle.actions", yaml: `levels: {throttle: {actions: "123456:accidental-token"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseString(t, minimal+tt.yaml+"\n")
			wantPath(t, err, tt.path)
			if strings.Contains(err.Error(), "123456") {
				t.Fatalf("error repeats a value from a plugin block: %v", err)
			}
		})
	}
}

func TestNestedEnvRefs(t *testing.T) {
	cfg, err := parseString(t, minimal+`outputs:
  - type: demo
    auth: {token_env: AST_NESTED}
    hosts:
      - {url_env: AST_LIST}
`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	err = CheckSecrets(cfg, env(map[string]string{"AST_LIST": "x"}))
	wantPath(t, err, "outputs[0].auth.token_env")
	if strings.Contains(err.Error(), "AST_LIST") {
		t.Errorf("a set variable was reported: %v", err)
	}
	if CheckSecrets(cfg, env(map[string]string{"AST_LIST": "x", "AST_NESTED": "y"})) != nil {
		t.Error("CheckSecrets failed with every variable set")
	}

	_, err = parseString(t, minimal+"outputs: [{type: demo, auth: {token_env: 'not a name'}}]\n")
	wantPath(t, err, "outputs[0].auth.token_env")
}

func TestEnvRefs(t *testing.T) {
	cfg, err := LoadPreset()
	if err != nil {
		t.Fatalf("LoadPreset: %v", err)
	}
	var got []string
	for _, r := range EnvRefs(cfg) {
		got = append(got, r.Path+"="+r.Var)
	}
	want := "outputs[1].push_url_env=KUMA_PUSH_URL outputs[2].token_env=TG_TOKEN outputs[2].chat_env=TG_CHAT"
	if strings.Join(got, " ") != want {
		t.Errorf("EnvRefs = %q, want %q", got, want)
	}
}
