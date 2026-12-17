//go:build linux

package hostpoweroff

import (
	"context"
	"os/exec"
)

// supported says whether the action can run on this OS.
const supported = true

type execRunner struct{}

// Run runs the command and waits for it to end.
func (execRunner) Run(ctx context.Context, name string, args ...string) error {
	return exec.CommandContext(ctx, name, args...).Run()
}

// defaultRunner is the real runner. Only the factory reaches it.
func defaultRunner() Runner { return execRunner{} }
