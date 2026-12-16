package plugin

import "strconv"

// Metric names are dotted, carry a float64 value in SI units (A, V, W, °C,
// MHz) and are raw readings only.
//
// The core derives gpu.pin_current_max, gpu.pin_spread and
// gpu.pin_voltage_min from the pin metrics. A source never emits them.
const (
	// MetricGPUPower is the GPU board power in W. Source: nvml.
	MetricGPUPower = "gpu.power"
	// MetricGPUPowerLimit is the GPU power limit in W. Source: nvml.
	MetricGPUPowerLimit = "gpu.power_limit"
	// MetricGPUTemperature is the GPU temperature in °C. Source: nvml.
	MetricGPUTemperature = "gpu.temperature"
	// MetricGPUClockGraphics is the graphics clock in MHz. Source: nvml.
	MetricGPUClockGraphics = "gpu.clock.graphics"
	// MetricGPUThrottleReasons is the NVML throttle reasons bitmask.
	// Source: nvml.
	MetricGPUThrottleReasons = "gpu.throttle_reasons"

	// MetricPSURail12VCurrent is the current of the PSU 12 V rail in A.
	// Source: hwmon (corsair-psu).
	MetricPSURail12VCurrent = "psu.rail12v.current"
	// MetricPSURail12VPower is the power of the PSU 12 V rail in W.
	// Source: hwmon (corsair-psu).
	MetricPSURail12VPower = "psu.rail12v.power"
	// MetricPSUTemperature is the PSU temperature in °C.
	// Source: hwmon (corsair-psu).
	MetricPSUTemperature = "psu.temperature"

	// MetricGPUDriverNVIDIA is 1 when the nvidia driver is bound to the GPU
	// and 0 otherwise. Source: pcidriver.
	MetricGPUDriverNVIDIA = "gpu.driver.nvidia"
	// MetricGPUDriverVFIOPCI is 1 when the vfio-pci driver is bound to the
	// GPU and 0 otherwise. Source: pcidriver.
	MetricGPUDriverVFIOPCI = "gpu.driver.vfio_pci"
)

// PinCurrent is the metric name of the current of GPU power pin n
// ("gpu.pin<n>.current") in A. Source: astral-hwmon.
func PinCurrent(n int) string { return "gpu.pin" + strconv.Itoa(n) + ".current" }

// PinVoltage is the metric name of the voltage of GPU power pin n
// ("gpu.pin<n>.voltage") in V. Source: astral-hwmon.
func PinVoltage(n int) string { return "gpu.pin" + strconv.Itoa(n) + ".voltage" }
