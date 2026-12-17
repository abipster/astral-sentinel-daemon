package hostpoweroff

import (
	"errors"
	"fmt"
	"time"
)

const (
	defaultSyncTimeout = 3 * time.Second
	maxSyncTimeout     = 30 * time.Second
)

// Options are the YAML options of the action. The commands it runs are fixed
// in code and cannot be set here.
type Options struct {
	// SyncTimeout bounds the sync call. Default 3s; it must be above 0 and at
	// most 30s.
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
