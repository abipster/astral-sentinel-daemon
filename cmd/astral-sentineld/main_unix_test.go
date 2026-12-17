//go:build unix

package main

import (
	"context"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRun_StopsOnSIGTERM(t *testing.T) {
	var stdout, stderr safeBuffer
	done := make(chan int, 1)
	go func() {
		done <- run(context.Background(), []string{"run", "--config", validConfig(t)}, noEnv, &stdout, &stderr)
	}()
	waitForOutput(t, &stdout, "running") // the signal handler is registered by now
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 || !strings.Contains(stdout.String(), "stopped") {
			t.Fatalf("code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not stop on SIGTERM")
	}
}
