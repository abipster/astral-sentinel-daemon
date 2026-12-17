package prometheus

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// The values a snapshot field can take, so every state gets a series.
var (
	modes        = []string{"host", "vm", "switching"}
	sourceStates = []string{"available", "unavailable", "switching"}
)

// state is what one scrape renders: a consistent copy of what the plugin
// knows.
type state struct {
	snap      *plugin.Snapshot // nil before the first Observe
	level     int
	levelName string
	levelAt   time.Time // when level was taken; an older one never replaces it
	haveLevel bool
	events    map[string]uint64
}

// family is one metric with its lines.
type family struct {
	name, help, typ string
	lines           []string
	fromValues      bool
}

// page collects families, then writes them sorted.
type page struct {
	fams map[string]*family
}

func newPage() *page { return &page{fams: map[string]*family{}} }

// get returns the family called name, creating it on first use.
func (p *page) get(name, help, typ string) *family {
	f, ok := p.fams[name]
	if !ok {
		f = &family{name: name, help: help, typ: typ}
		p.fams[name] = f
	}
	return f
}

// add writes one line of the family called name; suffix is "_sum" or
// "_count" for a summary and "" otherwise.
func (p *page) add(name, help, typ, suffix string, val string, labels ...string) {
	f := p.get(name, help, typ)
	f.lines = append(f.lines, name+suffix+formatLabels(labels)+" "+val)
}

// bytes writes the page: families sorted by name, lines sorted within each.
func (p *page) bytes() []byte {
	names := make([]string, 0, len(p.fams))
	for n := range p.fams {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		f := p.fams[n]
		sort.Strings(f.lines)
		b.WriteString("# HELP " + n + " " + escapeHelp(f.help) + "\n")
		b.WriteString("# TYPE " + n + " " + f.typ + "\n")
		for _, l := range f.lines {
			b.WriteString(l + "\n")
		}
	}
	return []byte(b.String())
}

// render writes st in the Prometheus text format.
func render(st state) []byte {
	p := newPage()
	p.renderExporter(st)
	if st.haveLevel {
		p.add(namePrefix+"level", "Current level: 0 is ok, 1 to 5 are the levels above it.", "gauge", "", num(float64(st.level)))
		if st.levelName != "" {
			p.add(namePrefix+"level_info", "Name of the current level, always 1.", "gauge", "", "1", "name", st.levelName)
		}
	}
	if s := st.snap; s != nil {
		p.renderMode(s.Mode)
		p.renderSources(s.Sources)
		p.renderLoop(s.Loop)
		p.renderPlugins(s.Plugins)
		p.renderValues(s.Values) // last: a value never replaces a family above
	}
	return p.bytes()
}

// renderExporter writes the series about the exporter itself. The snapshot
// timestamp is 0 before the first Observe, so an alert on its age fires.
func (p *page) renderExporter(st state) {
	ts := 0.0
	if st.snap != nil && !st.snap.At.IsZero() {
		ts = float64(st.snap.At.UnixNano()) / float64(time.Second)
	}
	p.add(namePrefix+"snapshot_timestamp_seconds", "Unix time of the last snapshot, 0 before the first.", "gauge", "", num(ts))
	f := p.get(namePrefix+"events_total", "Events the output received, by kind.", "counter")
	for kind, n := range st.events {
		f.lines = append(f.lines, f.name+formatLabels([]string{"kind", kind})+" "+strconv.FormatUint(n, 10))
	}
}

func (p *page) renderMode(mode string) {
	if mode == "" {
		return
	}
	all := modes
	if !contains(all, mode) {
		all = append(append([]string(nil), modes...), mode)
	}
	for _, m := range all {
		p.add(namePrefix+"mode", "Host mode: 1 for the current mode, 0 for the others.", "gauge", "", b2s(m == mode), "mode", m)
	}
}

func (p *page) renderSources(sources []plugin.SourceState) {
	for _, s := range sources {
		states := sourceStates
		if !contains(states, s.State) {
			states = append(append([]string(nil), sourceStates...), s.State)
		}
		for _, st := range states {
			p.add(namePrefix+"source_state", "Source availability: 1 for the current state, 0 for the others.", "gauge", "",
				b2s(st == s.State), "source", s.Name, "state", st)
		}
		p.add(namePrefix+"source_degraded", "1 when the source has been missing longer than expected.", "gauge", "",
			b2s(s.Degraded), "source", s.Name)
		p.add(namePrefix+"source_read_errors_total", "Failed reads of the source.", "counter", "",
			strconv.FormatUint(s.Errors, 10), "source", s.Name)
		p.add(namePrefix+"source_read_timeouts_total", "Reads of the source that timed out.", "counter", "",
			strconv.FormatUint(s.Timeouts, 10), "source", s.Name)
	}
}

func (p *page) renderLoop(l plugin.LoopStats) {
	u := func(v uint64) string { return strconv.FormatUint(v, 10) }
	p.add(namePrefix+"loop_ticks_total", "Completed sampling ticks.", "counter", "", u(l.Ticks))
	p.add(namePrefix+"loop_overruns_total", "Ticks that took longer than the interval.", "counter", "", u(l.Overruns))
	p.add(namePrefix+"loop_dropped_events_total", "Events the loop could not hand to the host.", "counter", "", u(l.DroppedEvents))
	lat := namePrefix + "loop_latency_seconds"
	p.add(lat, "Time one tick took.", "summary", "_sum", num(l.Sum.Seconds()))
	p.add(lat, "Time one tick took.", "summary", "_count", u(l.Ticks))
	p.add(namePrefix+"loop_latency_last_seconds", "Time the last tick took, in seconds.", "gauge", "", num(l.Last.Seconds()))
	p.add(namePrefix+"loop_latency_max_seconds", "Time the longest tick took, in seconds.", "gauge", "", num(l.Max.Seconds()))
}

func (p *page) renderPlugins(list []plugin.PluginCounters) {
	const help = "Failed plugin calls, by reason: error, panic, timeout or dropped."
	for _, c := range list {
		for _, r := range []struct {
			reason string
			n      uint64
		}{{"error", c.Errors}, {"panic", c.Panics}, {"timeout", c.Timeouts}, {"dropped", c.Dropped}} {
			p.add(namePrefix+"plugin_errors_total", help, "counter", "",
				strconv.FormatUint(r.n, 10), "kind", c.Kind, "type", c.Type, "reason", r.reason)
		}
	}
}

// renderValues writes one gauge per reading, in name order so that when two
// names map to the same series the first wins. A name that would land in a
// family written above is skipped.
func (p *page) renderValues(values map[string]float64) {
	names := make([]string, 0, len(values))
	for n := range values {
		names = append(names, n)
	}
	sort.Strings(names)
	seen := map[string]bool{}
	for _, n := range names {
		s := seriesFor(n)
		if f, ok := p.fams[s.metric]; ok && !f.fromValues {
			continue
		}
		line := s.metric + formatLabels(s.labels)
		if seen[line] {
			continue
		}
		seen[line] = true
		p.get(s.metric, s.help, "gauge").fromValues = true
		p.add(s.metric, s.help, "gauge", "", num(values[n]), s.labels...)
	}
}

// num formats a float the way Prometheus reads it: NaN, +Inf and -Inf for
// the special values.
func num(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

func b2s(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// formatLabels writes name, value pairs as {name="value",...}, or "" for none.
func formatLabels(kv []string) string {
	if len(kv) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteByte('{')
	for i := 0; i+1 < len(kv); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(kv[i] + `="` + escapeLabel(kv[i+1]) + `"`)
	}
	b.WriteByte('}')
	return b.String()
}

var (
	labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	helpEscaper  = strings.NewReplacer(`\`, `\\`, "\n", `\n`)
)

func escapeLabel(s string) string { return labelEscaper.Replace(s) }
func escapeHelp(s string) string  { return helpEscaper.Replace(s) }
