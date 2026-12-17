package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// safeBuffer is a bytes.Buffer that run's goroutines and the test can share.
type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func noEnv(string) (string, bool) { return "", false }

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
		{name: "no args", args: nil, wantCode: 2, wantStderr: "usage: astral-sentineld"},
		{name: "unknown flag", args: []string{"-nope"}, wantCode: 2},
		{name: "help", args: []string{"-h"}, wantCode: 0},
		{name: "unknown command", args: []string{"nope"}, wantCode: 2},
		{name: "check without file", args: []string{"check"}, wantCode: 2},
		{name: "check valid", args: []string{"check", testdata + "valid.yaml"},
			env: map[string]string{"AST_TEST_TOKEN": "x"}, wantCode: 0, wantStdout: testdata + "valid.yaml: ok"},
		{name: "check invalid", args: []string{"check", testdata + "invalid.yaml"},
			wantCode: 1, wantStderr: "rules[0].abov: unknown field"},
		{name: "run unknown flag", args: []string{"run", "--nope"}, wantCode: 2},
		{name: "run help", args: []string{"run", "-h"}, wantCode: 0},
		{name: "run extra argument", args: []string{"run", "extra"}, wantCode: 2},
		{name: "run missing file", args: []string{"run", "--config", filepath.Join(t.TempDir(), "none.yaml")}, wantCode: 1, wantStderr: "no such file"},
		{name: "run invalid file", args: []string{"run", "--config", testdata + "invalid.yaml"},
			wantCode: 1, wantStderr: "rules[0].abov: unknown field"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lookup := func(name string) (string, bool) {
				v, ok := tt.env[name]
				return v, ok
			}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), tt.args, lookup, &stdout, &stderr)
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

// runArgs runs the daemon on validConfig with a control socket of its own.
func runArgs(t *testing.T) []string {
	t.Helper()
	dir, err := os.MkdirTemp("", "run") // short: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return []string{"run", "--config", validConfig(t), "--control-socket", filepath.Join(dir, "c.sock")}
}

// validConfig writes a config that only names registered plugins.
func validConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	text := `version: 1
sources:
  - {type: hwmon, root: ` + dir + `, name: fake, attributes: [{file: curr2_input, metric: psu.rail12v.current}]}
  - {type: pcidriver, root: ` + dir + `, device: fake-device}
rules:
  - {metric: gpu.pin_current_max, above: 9.0, for: 2s, level: throttle}
`
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRun_StartsAndStopsFromConfig(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var stdout, stderr safeBuffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, runArgs(t), noEnv, &stdout, &stderr)
	}()
	waitForOutput(t, &stdout, "running")
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit code = %d, stderr: %s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return after the context was canceled")
	}
	if !strings.Contains(stdout.String(), "stopped") {
		t.Errorf("stdout = %q", stdout.String())
	}
}

func TestRun_BadConfigAtStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.yaml")
	text := "version: 1\nsources: [{type: hwmon, name: x, attributes: [{file: f, metric: m}]}]\n" +
		"rules: [{metric: m, above: 9, for: 2s, level: throttle}]\noutputs: [{type: nope}]\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"run", "--config", path}, noEnv, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	for _, want := range []string{path + ": outputs[0]:", `unknown output type "nope"`} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr = %q, want it to hold %q", stderr.String(), want)
		}
	}
}

func TestRun_SecretsAreCheckedBeforeStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	text := "version: 1\nsources: [{type: hwmon, name: x, token_env: SRC_TOKEN, attributes: [{file: f, metric: m}]}]\n" +
		"rules: [{metric: m, above: 9, for: 2s, level: throttle}]\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := run(context.Background(), []string{"run", "--config", path}, noEnv, &bytes.Buffer{}, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "sources[0].token_env") {
		t.Fatalf("code = %d, stderr = %q", code, stderr.String())
	}
}

// TestRun_ExampleConfig: check accepts the example, run stops with a clear
// error until the operator sets the real values.
func TestRun_ExampleConfig(t *testing.T) {
	example := filepath.Join("..", "..", "examples", "astral-sentinel.yaml")
	env := map[string]string{"KUMA_PUSH_URL": "x"}
	lookup := func(n string) (string, bool) { v, ok := env[n]; return v, ok }
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"check", example}, lookup, &stdout, &stderr); code != 0 {
		t.Fatalf("check = %d: %s", code, stderr.String())
	}
	stderr.Reset()
	if code := run(context.Background(), []string{"run", "--config", example}, lookup, &stdout, &stderr); code != 1 {
		t.Fatalf("run = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "sources[3]") || !strings.Contains(stderr.String(), "device is required") {
		t.Errorf("stderr = %q, want the pcidriver device error", stderr.String())
	}
}

func TestRun_DefaultConfigPath(t *testing.T) {
	if defaultConfigPath != "/etc/astral-sentinel/astral-sentinel.yaml" {
		t.Fatalf("defaultConfigPath = %q", defaultConfigPath)
	}
	if _, err := os.Stat(defaultConfigPath); err == nil {
		t.Skip("a config exists at the default path")
	}
	var stderr bytes.Buffer
	if code := run(context.Background(), []string{"run"}, noEnv, &bytes.Buffer{}, &stderr); code != 1 || !strings.Contains(stderr.String(), defaultConfigPath) {
		t.Fatalf("code = %d, stderr = %q, want the default path named", code, stderr.String())
	}
}

func waitForOutput(t *testing.T, b *safeBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(b.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("output %q never held %q", b.String(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
