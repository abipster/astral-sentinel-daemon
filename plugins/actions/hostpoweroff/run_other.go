//go:build !linux

package hostpoweroff

import (
	"context"
	"errors"
)

// supported says whether the action can run on this OS.
const supported = false

var errLinuxOnly = errors.New("host_poweroff is supported on Linux only")

type unsupportedRunner struct{}

// Run always fails: nothing is ever run on this OS.
func (unsupportedRunner) Run(context.Context, string, ...string) error { return errLinuxOnly }

func defaultRunner() Runner { return unsupportedRunner{} }
