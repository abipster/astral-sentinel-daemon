//go:build linux

package hostpoweroff

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// waitDelay is how long Run waits after the context ends for the process to
// exit and its output to close. A process in uninterruptible sleep does not
// die on kill; after this delay Run returns anyway.
const waitDelay = 500 * time.Millisecond

// supported says whether the action can run on this OS.
const supported = true

type execRunner struct{}

// Run runs the command and waits for it to end.
func (execRunner) Run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = waitDelay
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

// defaultRunner is the real runner. Only the factory reaches it.
func defaultRunner() Runner { return execRunner{} }
