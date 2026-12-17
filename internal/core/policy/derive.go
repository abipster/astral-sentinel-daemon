package policy

import "github.com/abipster/astral-sentinel-daemon/pkg/plugin"

// The metrics Derive adds. Sources never emit them.
const (
	// MetricPinCurrentMax is the highest pin current, in A.
	MetricPinCurrentMax = "gpu.pin_current_max"
	// MetricPinSpread is the highest minus the lowest pin current, in A.
	MetricPinSpread = "gpu.pin_spread"
	// MetricPinVoltageMin is the lowest pin voltage, in V.
	MetricPinVoltageMin = "gpu.pin_voltage_min"
)

// pinCount is the number of power pins of a 12V-2x6 connector.
const pinCount = 6

// Derive returns a copy of r with the derived pin metrics added:
// MetricPinCurrentMax and MetricPinSpread from gpu.pin1.current to
// gpu.pin6.current, and MetricPinVoltageMin from the pin voltages.
//
// A derived metric needs all six inputs, each finite; otherwise it is left
// out (a partial set is unknown, never the max of the rest). Its At is the
// oldest input At, so it is never fresher than its inputs. Derive does not
// check freshness: pass it Known readings. A derived metric already in r is
// kept as it is.
func Derive(r Readings) Readings {
	out := make(Readings, len(r))
	for name, rd := range r {
		out[name] = rd
	}
	if lo, hi, ok := pinRange(r, plugin.PinCurrent); ok {
		addIfAbsent(out, MetricPinCurrentMax, hi)
		addIfAbsent(out, MetricPinSpread, Reading{Value: hi.Value - lo.Value, At: hi.At})
	}
	if lo, _, ok := pinRange(r, plugin.PinVoltage); ok {
		addIfAbsent(out, MetricPinVoltageMin, lo)
	}
	return out
}

// pinRange returns the lowest and highest value of the six pin metrics named
// by name, each with the oldest At of the six. ok is false unless all six are
// present and finite.
func pinRange(r Readings, name func(int) string) (lo, hi Reading, ok bool) {
	for n := 1; n <= pinCount; n++ {
		rd, present := r[name(n)]
		if !present || !finite(rd.Value) {
			return Reading{}, Reading{}, false
		}
		if n == 1 {
			lo, hi = rd, rd
			continue
		}
		lo.Value = min(lo.Value, rd.Value)
		hi.Value = max(hi.Value, rd.Value)
		if rd.At.Before(lo.At) {
			lo.At = rd.At
		}
	}
	hi.At = lo.At
	return lo, hi, true
}

func addIfAbsent(r Readings, name string, rd Reading) {
	if _, ok := r[name]; !ok {
		r[name] = rd
	}
}
