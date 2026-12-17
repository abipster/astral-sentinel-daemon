package prometheus

import (
	"regexp"
	"strings"
)

// namePrefix starts every series the plugin writes.
const namePrefix = "astral_"

// pinRe matches the per-pin metrics, such as gpu.pin1.current.
var pinRe = regexp.MustCompile(`^gpu\.pin(\d+)\.(.+)$`)

// series is a Prometheus metric name with its labels, for one value.
type series struct {
	metric string
	labels []string // name, value pairs
	help   string
}

// seriesFor maps a dotted metric name to its series. The name is prefixed
// with "astral_", lowercased, and every character outside [a-z0-9] becomes
// "_". The per-pin metrics gpu.pin<N>.<field> share one series per field and
// carry the pin number as a label, so they graph together.
func seriesFor(name string) series {
	if m := pinRe.FindStringSubmatch(name); m != nil {
		return series{
			metric: namePrefix + "gpu_pin_" + sanitize(m[2]),
			labels: []string{"pin", m[1]},
			help:   "Reading of gpu.pin<N>." + m[2] + unit("gpu.pin."+m[2]) + ", by pin.",
		}
	}
	return series{
		metric: namePrefix + sanitize(name),
		help:   "Reading of " + name + unit(name) + ".",
	}
}

// sanitize lowercases s and turns every character outside [a-z0-9] into "_".
func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		}
		return '_'
	}, s)
}

// unit returns " in <unit>" for the metrics whose unit is known. Units live
// in HELP, never in the series name.
func unit(name string) string {
	switch {
	case strings.HasSuffix(name, ".current"), name == "gpu.pin_spread", name == "gpu.pin_current_max":
		return " in A"
	case strings.HasSuffix(name, ".voltage"), name == "gpu.pin_voltage_min":
		return " in V"
	case strings.HasSuffix(name, ".power"), strings.HasSuffix(name, ".power_limit"):
		return " in W"
	case strings.HasSuffix(name, ".temperature"):
		return " in °C"
	case strings.HasPrefix(name, "gpu.clock."):
		return " in MHz"
	}
	return ""
}
