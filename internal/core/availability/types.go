package availability

import (
	"errors"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// State is the availability of one source.
type State string

// The states of a source.
const (
	// StateAvailable means the last read succeeded.
	StateAvailable State = "available"
	// StateUnavailable means the last read failed or gave no result.
	StateUnavailable State = "unavailable"
	// StateSwitching means a GPU source while the mode is switching. Its
	// read result is ignored.
	StateSwitching State = "switching"
)

// Mode is where the GPU is bound.
type Mode string

// The modes of the host.
const (
	// ModeHost means the nvidia driver owns the GPU.
	ModeHost Mode = "host"
	// ModeVM means the vfio-pci driver owns the GPU (passed to a VM).
	ModeVM Mode = "vm"
	// ModeSwitching means neither driver, or both, own the GPU.
	ModeSwitching Mode = "switching"
)

// Reason says why a source is not available. It is empty when it is
// available or switching.
type Reason string

// The reasons a source is unavailable.
const (
	// ReasonNone is the empty reason.
	ReasonNone Reason = ""
	// ReasonDeviceGone is plugin.ErrDeviceGone.
	ReasonDeviceGone Reason = "device_gone"
	// ReasonReadFailed is plugin.ErrReadFailed or any other error.
	ReasonReadFailed Reason = "read_failed"
	// ReasonTimeout is plugin.ErrReadTimeout.
	ReasonTimeout Reason = "timeout"
	// ReasonNotSupported is plugin.ErrNotSupported.
	ReasonNotSupported Reason = "not_supported"
	// ReasonNoResult means the loop gave no result for a configured source.
	ReasonNoResult Reason = "no_result"
)

// ErrBadOptions is returned by New for an empty or duplicate source name or a
// negative Grace. A zero Grace or an empty ModeSource takes its default.
var ErrBadOptions = errors.New("bad availability options")

// Defaults of Options. They are Go defaults for now, not config values.
const (
	// DefaultGrace is how long an expected source may be missing before it
	// is degraded.
	DefaultGrace = 60 * time.Second
	// DefaultModeSource is the source whose values give the mode.
	DefaultModeSource = "pcidriver"
)

// DefaultGPUSources returns the sources on the GPU side: they are not
// expected in VM mode and are switching in switching mode.
func DefaultGPUSources() []string { return []string{"astral_hwmon", "nvml"} }

// Result is one source's outcome for one loop. Err is nil on success. When
// Err is not nil the Sample is discarded.
type Result struct {
	Source string
	Sample plugin.Sample
	Err    error
}

// Options tunes a Tracker. A zero field takes its default.
type Options struct {
	// Grace is how long an expected source may be missing before it is
	// degraded. Default DefaultGrace.
	Grace time.Duration
	// ModeSource is the source with the gpu.driver.* metrics. Default
	// DefaultModeSource. If it is not a configured source, the mode stays
	// host.
	ModeSource string
	// GPUSources are the sources on the GPU side. Default
	// DefaultGPUSources.
	GPUSources []string
}

// Output is what one Step gives the caller.
type Output struct {
	// Samples holds the unchanged sample of each available source, sorted
	// by source name, and nothing else. Feed it to the policy engine.
	Samples []plugin.Sample
	// Events are the changes of this Step, in a fixed order: the mode
	// change, then the source events by source name, then ModeStuck.
	Events []Event
	// Status is the state after this Step.
	Status Status
}

// Status is a snapshot of the tracker.
type Status struct {
	Mode      Mode
	ModeSince time.Time
	// Sources is sorted by name.
	Sources []SourceStatus
}

// SourceStatus is the status of one source.
type SourceStatus struct {
	Name   string
	State  State
	Reason Reason
	// Since is when State last changed.
	Since time.Time
	// Expected is true when the source is expected to be readable in the
	// current mode.
	Expected bool
	// Degraded is true when the source is expected, not available and its
	// grace is over.
	Degraded bool
}
