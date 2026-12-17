//go:build linux

package hostpoweroff

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The exec runner is only ever given harmless commands here.
func TestExecRunner_RunsHarmlessCommands(t *testing.T) {
	r := defaultRunner()
	if err := r.Run(context.Background(), "true"); err != nil {
		t.Errorf("true: %v", err)
	}
	if err := r.Run(context.Background(), "false"); err == nil {
		t.Error("false: want an error")
	}
}

// A command that ignores its context's end through a child that keeps the
// output open must not hold Run: WaitDelay lets it return.
func TestExecRunner_ReturnsWhenOutputStaysOpen(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := defaultRunner().Run(ctx, "/bin/sh", "-c", "sleep 30 & wait")
	if err == nil {
		t.Error("want an error")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Run blocked for %v", d)
	}
}

func TestExecRunner_ErrorCarriesStderr(t *testing.T) {
	err := defaultRunner().Run(context.Background(), "/bin/sh", "-c", "echo oops >&2; exit 3")
	if err == nil || !strings.Contains(err.Error(), "oops") {
		t.Errorf("err = %v", err)
	}
}
