package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	const testdata = "../../internal/core/config/testdata/"
	tests := []struct {
		name       string
		args       []string
		env        map[string]string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{name: "version", args: []string{"-version"}, wantCode: 0, wantStdout: "astral-sentineld "},
		{name: "no args", args: nil, wantCode: 1},
		{name: "unknown flag", args: []string{"-nope"}, wantCode: 2},
		{name: "unknown command", args: []string{"nope"}, wantCode: 2},
		{name: "check without file", args: []string{"check"}, wantCode: 2},
		{name: "check valid", args: []string{"check", testdata + "valid.yaml"},
			env: map[string]string{"AST_TEST_TOKEN": "x"}, wantCode: 0, wantStdout: testdata + "valid.yaml: ok"},
		{name: "check invalid", args: []string{"check", testdata + "invalid.yaml"},
			wantCode: 1, wantStderr: "rules[0].abov: unknown field"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lookup := func(name string) (string, bool) {
				v, ok := tt.env[name]
				return v, ok
			}
			var stdout, stderr bytes.Buffer
			code := run(tt.args, lookup, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d (stderr: %q)", code, tt.wantCode, stderr.String())
			}
			if tt.wantStdout != "" && !strings.HasPrefix(stdout.String(), tt.wantStdout) {
				t.Errorf("stdout = %q, want prefix %q", stdout.String(), tt.wantStdout)
			}
			if tt.wantStderr != "" && !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Errorf("stderr = %q, want it to hold %q", stderr.String(), tt.wantStderr)
			}
			if tt.wantCode == 2 && !strings.Contains(stderr.String(), "astral-sentineld") {
				t.Errorf("stderr = %q, want it to name the command", stderr.String())
			}
		})
	}
}
