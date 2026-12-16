package config

import (
	"bytes"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	withToken := env(map[string]string{"AST_TEST_TOKEN": "x"})
	tests := []struct {
		name       string
		file       string
		lookup     LookupFunc
		wantCode   int
		wantStdout string
		wantStderr []string
	}{
		{name: "valid", file: "testdata/valid.yaml", lookup: withToken, wantCode: CheckOK,
			wantStdout: "testdata/valid.yaml: ok\n"},
		{name: "invalid", file: "testdata/invalid.yaml", lookup: withToken, wantCode: CheckInvalid,
			wantStderr: []string{"testdata/invalid.yaml: rules[0].abov: unknown field (line 5)"}},
		{name: "secret unset", file: "testdata/valid.yaml", lookup: env(nil), wantCode: CheckInvalid,
			wantStderr: []string{"outputs[0].token_env: environment variable AST_TEST_TOKEN is not set"}},
		{name: "missing file", file: "testdata/nope.yaml", lookup: withToken, wantCode: CheckInvalid,
			wantStderr: []string{"nope.yaml"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := Check(tt.file, tt.lookup, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d (stderr: %q)", code, tt.wantCode, stderr.String())
			}
			if stdout.String() != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.wantStdout)
			}
			for _, s := range tt.wantStderr {
				if !strings.Contains(stderr.String(), s) {
					t.Errorf("stderr = %q, want it to hold %q", stderr.String(), s)
				}
			}
		})
	}
}
