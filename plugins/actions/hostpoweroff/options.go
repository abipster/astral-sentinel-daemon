package hostpoweroff

import (
	"errors"
	"fmt"
	"time"
)

const (
	// The host bounds a whole Apply call (host.DefaultTimeout, 5s). Sync is
	// best effort, so its bound stays well under that, and the power-off
	// keeps its own time after it.
	defaultSyncTimeout = 2 * time.Second
	maxSyncTimeout     = 3 * time.Second
)

// Options are the YAML options of the action. The commands it runs are fixed
// in code and cannot be set here.
type Options struct {
	// SyncTimeout bounds the sync call. Sync is best effort: when it fails or
	// times out, the power-off still runs. Default 2s; it must be above 0 and
	// at most 3s, so that sync cannot use up the host's time for the call.
	SyncTimeout time.Duration `yaml:"sync_timeout"`
}

// withDefaults returns o with unset values replaced by their defaults.
func (o Options) withDefaults() Options {
	if o.SyncTimeout == 0 {
		o.SyncTimeout = defaultSyncTimeout
	}
	return o
}

// validate checks o, which must already have its defaults.
func (o Options) validate() error {
	if o.SyncTimeout <= 0 {
		return errors.New("sync_timeout must be greater than 0")
	}
	if o.SyncTimeout > maxSyncTimeout {
		return fmt.Errorf("sync_timeout must be at most %s", maxSyncTimeout)
	}
	return nil
}
