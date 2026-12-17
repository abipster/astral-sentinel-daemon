// Package hostpoweroff is the host_poweroff action: it flushes disks with
// sync and then powers the host off with systemctl.
//
// It is only the last step. The countdown, cancel, final sensor check and
// arming belong to the executor, which sets Request.DryRun when the host must
// not be powered off.
package hostpoweroff

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// Name is the registered name of the action.
const Name = "host_poweroff"

// The commands are fixed: no config value reaches them. They are absolute
// paths, so the unit's PATH does not matter.
const (
	defaultSyncPath      = "/usr/bin/sync"
	defaultSystemctlPath = "/usr/bin/systemctl"

	// poweroffTimeout bounds the power-off step. It does not depend on the
	// caller's context: systemctl --no-block only queues the job, and it must
	// still run when the caller's time is nearly spent.
	poweroffTimeout = 2 * time.Second
)

var poweroffArgs = []string{"--no-block", "poweroff"}

// Runner runs one command. Tests inject a fake; the real one is exec-based.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) error
}

// Action powers the host off.
type Action struct {
	opts Options
	run  Runner

	// The command paths; tests in this package replace them.
	syncPath, systemctlPath string
}

var _ plugin.Action = (*Action)(nil)

// New returns an Action. A nil run selects the platform default runner.
func New(opts Options, run Runner) *Action {
	if run == nil {
		run = defaultRunner()
	}
	return &Action{
		opts:          opts.withDefaults(),
		run:           run,
		syncPath:      defaultSyncPath,
		systemctlPath: defaultSystemctlPath,
	}
}

// Name returns the registered name.
func (a *Action) Name() string { return Name }

// Apply runs sync and then systemctl --no-block poweroff. With req.DryRun it
// runs nothing. Sync is best effort: whether it works, fails or times out,
// the power-off is always tried, because systemctl poweroff syncs by itself
// and the aim is to stop the load. The power-off gets its own timeout and is
// not cut short when ctx ends during sync.
func (a *Action) Apply(ctx context.Context, req plugin.Request) (plugin.Result, error) {
	if err := ctx.Err(); err != nil {
		return plugin.Result{}, err
	}
	if req.DryRun {
		return plugin.Result{Summary: "dry-run: would run sync, then systemctl --no-block poweroff"}, nil
	}

	syncErr := a.sync(ctx)
	summary := "sync ok, poweroff queued"
	if syncErr != nil {
		summary = fmt.Sprintf("sync failed: %v, poweroff queued", syncErr)
	}

	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), poweroffTimeout)
	defer cancel()
	if err := a.run.Run(pctx, a.systemctlPath, poweroffArgs...); err != nil {
		if syncErr != nil {
			err = errors.Join(fmt.Errorf("sync: %w", syncErr), err)
		}
		failed := "poweroff failed"
		if syncErr != nil {
			failed = fmt.Sprintf("sync failed: %v, poweroff failed", syncErr)
		}
		return plugin.Result{Summary: failed},
			fmt.Errorf("host_poweroff: poweroff: %w", err)
	}
	return plugin.Result{Summary: summary}, nil
}

// sync runs sync with its own timeout.
func (a *Action) sync(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, a.opts.SyncTimeout)
	defer cancel()
	return a.run.Run(ctx, a.syncPath)
}

// Revert does nothing: there is nothing to restore after a power-off.
func (a *Action) Revert(context.Context, plugin.State) error { return nil }

// Close does nothing.
func (a *Action) Close() error { return nil }
