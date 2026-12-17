package hostpoweroff

import (
	"errors"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

func init() { plugin.RegisterAction(Name, newFromConfig) }

// newFromConfig is the action factory. It builds the real runner, so tests
// that must not power off the machine use New with a fake instead.
func newFromConfig(cfg plugin.ActionConfig, _ plugin.Env) (plugin.Action, error) {
	var opts Options
	if err := plugin.DecodeOptions(cfg.Raw, &opts); err != nil {
		return nil, err
	}
	opts = opts.withDefaults()
	if err := opts.validate(); err != nil {
		return nil, err
	}
	if !supported {
		return nil, errors.New("host_poweroff is supported on Linux only")
	}
	return New(opts, nil), nil
}
