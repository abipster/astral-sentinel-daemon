package journal

import (
	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
)

// The journald priorities (syslog severities), 0 the most severe.
const (
	prioAlert    = 1
	prioCritical = 2
	prioError    = 3
	prioWarning  = 4
	prioNotice   = 5
	prioInfo     = 6
)

// Priority returns the journald priority (0-7) of a level. A breach or a
// recovery takes the priority of the level it enters. The table is fixed in
// code: it is not a config key. A level outside the table logs at error, so a
// programming mistake stands out.
func Priority(l config.LevelName) int {
	switch l {
	case policy.LevelOK:
		return prioInfo
	case config.LevelWarn:
		return prioWarning
	case config.LevelThrottle, config.LevelLockClocks:
		return prioError
	case config.LevelPause:
		return prioCritical
	case config.LevelPoweroff:
		return prioAlert
	}
	return prioError
}
