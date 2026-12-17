//go:build linux

package hostpoweroff

import (
	"context"
	"testing"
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
