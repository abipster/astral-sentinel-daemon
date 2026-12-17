package availability

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

var t0 = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

const (
	hwmonGPU = "astral_hwmon"
	nvml     = "nvml"
	hwmonPSU = "hwmon"
	pcidrv   = "pcidriver"
)

var allSources = []string{hwmonGPU, nvml, hwmonPSU, pcidrv}

func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

func sample(sec int, kv ...any) plugin.Sample {
	v := map[string]float64{}
	for i := 0; i < len(kv); i += 2 {
		v[kv[i].(string)] = kv[i+1].(float64)
	}
	return plugin.Sample{At: at(sec), Values: v}
}

func driverSample(sec int, nvidia, vfio float64) plugin.Sample {
	return sample(sec, plugin.MetricGPUDriverNVIDIA, nvidia, plugin.MetricGPUDriverVFIOPCI, vfio)
}

// rig runs a tracker through a trace of one-second steps.
type rig struct {
	t      *testing.T
	tr     *Tracker
	nvidia float64
	vfio   float64
	errs   map[string]error // source -> error for the next Steps
	absent map[string]bool  // source -> no result
	events []Event          // all events so far
}

func newRig(t *testing.T) *rig {
	t.Helper()
	tr, err := New(allSources, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, tr: tr, nvidia: 1, errs: map[string]error{}, absent: map[string]bool{}}
}

func (r *rig) results(sec int) []Result {
	var out []Result
	for _, name := range allSources {
		if r.absent[name] {
			continue
		}
		res := Result{Source: name, Sample: sample(sec, name+".value", 1.0)}
		if name == pcidrv {
			res.Sample = driverSample(sec, r.nvidia, r.vfio)
		}
		res.Err = r.errs[name]
		out = append(out, res)
	}
	return out
}

func (r *rig) step(sec int) Output {
	r.t.Helper()
	out := r.tr.Step(at(sec), r.results(sec))
	r.events = append(r.events, out.Events...)
	return out
}

// run steps every second in [from, to].
func (r *rig) run(from, to int) Output {
	r.t.Helper()
	var out Output
	for s := from; s <= to; s++ {
		out = r.step(s)
	}
	return out
}

func (r *rig) setHost()      { r.nvidia, r.vfio = 1, 0 }
func (r *rig) setVM()        { r.nvidia, r.vfio = 0, 1 }
func (r *rig) setSwitching() { r.nvidia, r.vfio = 0, 0 }

func (r *rig) source(name string) SourceStatus {
	r.t.Helper()
	for _, s := range r.tr.Status().Sources {
		if s.Name == name {
			return s
		}
	}
	r.t.Fatalf("no source %q", name)
	return SourceStatus{}
}

func countEvents[E Event](evs []Event) int {
	n := 0
	for _, e := range evs {
		if _, ok := e.(E); ok {
			n++
		}
	}
	return n
}

func sampleNames(out Output) []string {
	var names []string
	for _, s := range out.Samples {
		for k := range s.Values {
			names = append(names, k)
		}
	}
	return names
}

func hasMetric(out Output, metric string) bool {
	for _, n := range sampleNames(out) {
		if n == metric {
			return true
		}
	}
	return false
}

func TestHealthyHostMode(t *testing.T) {
	r := newRig(t)
	out := r.step(0)
	if out.Status.Mode != ModeHost {
		t.Fatalf("mode = %v", out.Status.Mode)
	}
	for _, s := range out.Status.Sources {
		if s.State != StateAvailable || !s.Expected || s.Degraded {
			t.Errorf("%s = %+v", s.Name, s)
		}
	}
	if len(out.Samples) != 4 {
		t.Fatalf("samples = %d", len(out.Samples))
	}
	// Sorted by source name: astral_hwmon, hwmon, nvml, pcidriver.
	for i, m := range []string{"astral_hwmon.value", "hwmon.value", "nvml.value", plugin.MetricGPUDriverNVIDIA} {
		if _, ok := out.Samples[i].Values[m]; !ok {
			t.Errorf("sample %d lacks %s", i, m)
		}
	}
	if len(out.Events) != 0 {
		t.Errorf("first step events = %v", out.Events)
	}
	if out := r.run(1, 100); len(out.Events) != 0 || len(r.events) != 0 {
		t.Errorf("events = %v", r.events)
	}
}

func TestReadErrorMakesSourceUnavailable(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		reason Reason
	}{
		{"read failed", plugin.ErrReadFailed, ReasonReadFailed},
		{"timeout", plugin.ErrReadTimeout, ReasonTimeout},
		{"not supported", plugin.ErrNotSupported, ReasonNotSupported},
		{"device gone", plugin.ErrDeviceGone, ReasonDeviceGone},
		{"wrapped", fmt.Errorf("astral_hwmon: %w", plugin.ErrReadTimeout), ReasonTimeout},
		{"plain error", errors.New("boom"), ReasonReadFailed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.step(0)
			r.errs[hwmonGPU] = tc.err
			out := r.step(1)
			s := r.source(hwmonGPU)
			if s.State != StateUnavailable || s.Reason != tc.reason || !s.Since.Equal(at(1)) {
				t.Errorf("status = %+v", s)
			}
			if hasMetric(out, "astral_hwmon.value") {
				t.Error("metric of a failed source is in Samples")
			}
			if len(out.Samples) != 3 {
				t.Errorf("samples = %d, want 3", len(out.Samples))
			}
			for _, o := range []string{nvml, hwmonPSU, pcidrv} {
				if r.source(o).State != StateAvailable {
					t.Errorf("%s not available", o)
				}
			}
			if countEvents[SourceStateChanged](out.Events) != 1 {
				t.Errorf("events = %v", out.Events)
			}
			want := SourceStateChanged{At: at(1), Source: hwmonGPU, From: StateAvailable, To: StateUnavailable, Reason: tc.reason}
			if out.Events[0] != want {
				t.Errorf("event = %+v, want %+v", out.Events[0], want)
			}
		})
	}
}

func TestSingleTimeoutDoesNotAlert(t *testing.T) {
	r := newRig(t)
	r.run(0, 5)
	r.errs[nvml] = plugin.ErrReadTimeout
	r.step(6)
	if s := r.source(nvml); s.State != StateUnavailable || s.Degraded {
		t.Fatalf("status = %+v", s)
	}
	delete(r.errs, nvml)
	r.run(7, 200)
	if s := r.source(nvml); s.State != StateAvailable {
		t.Fatalf("status = %+v", s)
	}
	if n := countEvents[SourceDegraded](r.events); n != 0 {
		t.Errorf("SourceDegraded emitted %d times", n)
	}
}

func TestFailedReadDiscardsSample(t *testing.T) {
	tr, _ := New(allSources, Options{})
	res := []Result{
		{Source: hwmonGPU, Sample: sample(0, "x", 7.0), Err: plugin.ErrReadFailed},
		{Source: pcidrv, Sample: driverSample(0, 1, 0)},
	}
	out := tr.Step(at(0), res)
	if len(out.Samples) != 1 || hasMetric(out, "x") {
		t.Errorf("samples = %v", out.Samples)
	}
}

func TestDeviceGoneInHostModeDegradesAfterGrace(t *testing.T) {
	r := newRig(t)
	r.errs[hwmonGPU] = plugin.ErrDeviceGone
	r.run(0, 59)
	s := r.source(hwmonGPU)
	if s.State != StateUnavailable || !s.Expected || s.Degraded {
		t.Fatalf("t=59 status = %+v", s)
	}
	if n := countEvents[SourceDegraded](r.events); n != 0 {
		t.Fatalf("degraded before grace")
	}
	out := r.step(60)
	want := SourceDegraded{At: at(60), Source: hwmonGPU, Mode: ModeHost, Reason: ReasonDeviceGone, Since: at(0)}
	if len(out.Events) != 1 || out.Events[0] != want {
		t.Fatalf("events = %+v, want %+v", out.Events, want)
	}
	if !r.source(hwmonGPU).Degraded {
		t.Error("not degraded at t=60")
	}
	r.run(61, 600)
	if n := countEvents[SourceDegraded](r.events); n != 1 {
		t.Errorf("SourceDegraded emitted %d times", n)
	}
}

func TestDeviceGoneDuringSwitchIsExpected(t *testing.T) {
	r := newRig(t)
	r.step(-1)
	r.setSwitching()
	r.errs[hwmonGPU] = plugin.ErrDeviceGone
	r.errs[nvml] = plugin.ErrDeviceGone
	out := r.step(0)
	if out.Status.Mode != ModeSwitching {
		t.Fatalf("mode = %v", out.Status.Mode)
	}
	if len(out.Events) < 1 {
		t.Fatal("no events")
	}
	if out.Events[0] != (ModeChanged{At: at(0), From: ModeHost, To: ModeSwitching}) {
		t.Errorf("first event = %+v", out.Events[0])
	}
	r.run(1, 59)
	for _, n := range []string{hwmonGPU, nvml} {
		if s := r.source(n); s.State != StateSwitching || s.Reason != ReasonNone || s.Degraded || s.Expected {
			t.Errorf("%s = %+v", n, s)
		}
	}
	for _, s := range r.tr.Status().Sources {
		if s.Degraded {
			t.Errorf("%s degraded", s.Name)
		}
	}
	if n := countEvents[SourceDegraded](r.events); n != 0 {
		t.Errorf("SourceDegraded emitted %d times", n)
	}
}

func TestSwitchingGPUSourceThatReadsIsDropped(t *testing.T) {
	r := newRig(t)
	r.setSwitching()
	out := r.step(0)
	if s := r.source(nvml); s.State != StateSwitching {
		t.Fatalf("nvml = %+v", s)
	}
	if hasMetric(out, "nvml.value") || hasMetric(out, "astral_hwmon.value") {
		t.Error("GPU metrics in Samples while switching")
	}
	if !hasMetric(out, "hwmon.value") || !hasMetric(out, plugin.MetricGPUDriverNVIDIA) {
		t.Error("non-GPU metrics missing while switching")
	}
}

func TestGraceExpiryAfterSwitchBackToHost(t *testing.T) {
	r := newRig(t)
	r.setSwitching()
	r.errs[hwmonGPU] = plugin.ErrDeviceGone
	r.run(0, 9)
	r.setHost()
	r.run(10, 69)
	if s := r.source(hwmonGPU); s.Degraded || s.State != StateUnavailable {
		t.Fatalf("t=69 status = %+v", s)
	}
	if n := countEvents[SourceDegraded](r.events); n != 0 {
		t.Fatal("degraded at t=69")
	}
	out := r.step(70)
	want := SourceDegraded{At: at(70), Source: hwmonGPU, Mode: ModeHost, Reason: ReasonDeviceGone, Since: at(10)}
	found := false
	for _, e := range out.Events {
		if e == want {
			found = true
		}
	}
	if !found {
		t.Errorf("events = %+v, want %+v", out.Events, want)
	}
	r.run(71, 200)
	if n := countEvents[SourceDegraded](r.events); n != 1 {
		t.Errorf("SourceDegraded emitted %d times", n)
	}
}

func TestRecovery(t *testing.T) {
	r := newRig(t)
	r.errs[hwmonGPU] = plugin.ErrDeviceGone
	r.run(0, 60)
	if !r.source(hwmonGPU).Degraded {
		t.Fatal("not degraded")
	}
	delete(r.errs, hwmonGPU)
	out := r.step(61)
	if s := r.source(hwmonGPU); s.State != StateAvailable || s.Degraded || s.Reason != ReasonNone {
		t.Errorf("status = %+v", s)
	}
	if countEvents[SourceStateChanged](out.Events) != 1 || countEvents[SourceRestored](out.Events) != 1 {
		t.Errorf("events = %+v", out.Events)
	}
	if !hasMetric(out, "astral_hwmon.value") {
		t.Error("metrics not back in Samples")
	}
	// A later loss starts a new grace and a new alert.
	r.errs[hwmonGPU] = plugin.ErrReadFailed
	r.run(62, 121)
	if n := countEvents[SourceDegraded](r.events); n != 1 {
		t.Fatalf("degraded %d times before the new grace", n)
	}
	r.step(122)
	if n := countEvents[SourceDegraded](r.events); n != 2 {
		t.Errorf("SourceDegraded emitted %d times, want 2", n)
	}
}

func TestVMModeWithOnlyPSUSource(t *testing.T) {
	r := newRig(t)
	r.setVM()
	r.errs[hwmonGPU] = plugin.ErrDeviceGone
	r.errs[nvml] = plugin.ErrDeviceGone
	out := r.run(0, 600)
	if out.Status.Mode != ModeVM {
		t.Fatalf("mode = %v", out.Status.Mode)
	}
	for _, n := range []string{hwmonPSU, pcidrv} {
		if s := r.source(n); s.State != StateAvailable || !s.Expected {
			t.Errorf("%s = %+v", n, s)
		}
	}
	for _, n := range []string{hwmonGPU, nvml} {
		if s := r.source(n); s.State != StateUnavailable || s.Expected || s.Degraded {
			t.Errorf("%s = %+v", n, s)
		}
	}
	if n := countEvents[SourceDegraded](r.events); n != 0 {
		t.Errorf("SourceDegraded emitted %d times", n)
	}
	if len(out.Samples) != 2 || !hasMetric(out, "hwmon.value") || !hasMetric(out, plugin.MetricGPUDriverVFIOPCI) {
		t.Errorf("samples = %v", out.Samples)
	}
}

func TestVMModePSULost(t *testing.T) {
	r := newRig(t)
	r.setVM()
	r.errs[hwmonGPU] = plugin.ErrDeviceGone
	r.errs[nvml] = plugin.ErrDeviceGone
	r.errs[hwmonPSU] = plugin.ErrReadFailed
	r.run(0, 59)
	if n := countEvents[SourceDegraded](r.events); n != 0 {
		t.Fatal("degraded before grace")
	}
	r.step(60)
	if n := countEvents[SourceDegraded](r.events); n != 1 {
		t.Errorf("SourceDegraded emitted %d times", n)
	}
	for _, e := range r.events {
		if d, ok := e.(SourceDegraded); ok && (d.Source != hwmonPSU || d.Mode != ModeVM) {
			t.Errorf("event = %+v", d)
		}
	}
}

func TestDegradedSourceNotExpectedAnymoreIsRestored(t *testing.T) {
	r := newRig(t)
	r.errs[hwmonGPU] = plugin.ErrDeviceGone
	r.run(0, 60)
	r.setVM()
	out := r.step(61)
	if s := r.source(hwmonGPU); s.Degraded || s.Expected {
		t.Errorf("status = %+v", s)
	}
	if countEvents[SourceRestored](out.Events) != 1 {
		t.Errorf("events = %+v", out.Events)
	}
}

func TestModeFromPCIDriverValues(t *testing.T) {
	tests := []struct {
		name         string
		nvidia, vfio float64
		want         Mode
	}{
		{"host", 1, 0, ModeHost},
		{"vm", 0, 1, ModeVM},
		{"both zero", 0, 0, ModeSwitching},
		{"both one", 1, 1, ModeSwitching},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.step(0)
			r.nvidia, r.vfio = tc.nvidia, tc.vfio
			if got := r.step(1).Status.Mode; got != tc.want {
				t.Errorf("mode = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestModeHeldWhenPCIDriverUnreadable(t *testing.T) {
	r := newRig(t)
	r.setVM()
	r.step(0)
	for name, mutate := range map[string]func(){
		"error":        func() { r.errs[pcidrv] = plugin.ErrReadFailed },
		"no result":    func() { r.absent[pcidrv] = true },
		"missing keys": nil,
	} {
		if mutate == nil {
			out := r.tr.Step(at(1), []Result{{Source: pcidrv, Sample: sample(1, "other", 1.0)}})
			if out.Status.Mode != ModeVM {
				t.Errorf("%s: mode = %v", name, out.Status.Mode)
			}
			continue
		}
		mutate()
		if got := r.step(2).Status.Mode; got != ModeVM {
			t.Errorf("%s: mode = %v", name, got)
		}
		delete(r.errs, pcidrv)
		delete(r.absent, pcidrv)
	}
	// The mode source degrades like any expected source.
	r.errs[pcidrv] = plugin.ErrReadFailed
	r.run(3, 100)
	if !r.source(pcidrv).Degraded {
		t.Error("pcidriver not degraded")
	}
}

func TestFirstReadingInVMModeIsSilent(t *testing.T) {
	r := newRig(t)
	r.setVM()
	out := r.step(5)
	if countEvents[ModeChanged](out.Events) != 0 {
		t.Errorf("events = %+v", out.Events)
	}
	if out.Status.Mode != ModeVM || !out.Status.ModeSince.Equal(at(5)) {
		t.Errorf("status = %+v", out.Status)
	}
	r.setHost()
	out = r.step(6)
	if len(out.Events) < 1 || out.Events[0] != (ModeChanged{At: at(6), From: ModeVM, To: ModeHost}) {
		t.Errorf("events = %+v", out.Events)
	}
}

func TestFirstReadingAfterUnreadableModeSourceIsSilent(t *testing.T) {
	r := newRig(t)
	r.absent[pcidrv] = true
	r.step(0)
	r.absent[pcidrv] = false
	r.setVM()
	out := r.step(1)
	if countEvents[ModeChanged](out.Events) != 0 || out.Status.Mode != ModeVM {
		t.Errorf("out = %+v", out)
	}
}

func TestModeFlapDoesNotHideDeadPSUSensor(t *testing.T) {
	r := newRig(t)
	r.errs[hwmonPSU] = plugin.ErrDeviceGone
	for s := 0; s < 100; s++ {
		switch s % 20 {
		case 10:
			r.setVM()
		case 0:
			r.setHost()
		}
		r.step(s)
	}
	if !r.source(hwmonPSU).Degraded {
		t.Error("PSU sensor not degraded despite a mode that flaps faster than the grace")
	}
	for _, e := range r.events {
		if d, ok := e.(SourceDegraded); ok && d.Source == hwmonPSU && !d.Since.Equal(at(0)) {
			t.Errorf("Since = %v, want %v", d.Since, at(0))
		}
	}
}

func TestModeBeforeFirstReadingIsHost(t *testing.T) {
	r := newRig(t)
	r.absent[pcidrv] = true
	out := r.step(3)
	if out.Status.Mode != ModeHost || !out.Status.ModeSince.Equal(at(3)) {
		t.Errorf("status = %+v", out.Status)
	}
}

func TestSwitchingThatNeverEnds(t *testing.T) {
	r := newRig(t)
	r.setSwitching()
	r.run(0, 59)
	if n := countEvents[ModeStuck](r.events); n != 0 {
		t.Fatal("ModeStuck before grace")
	}
	out := r.step(60)
	if len(out.Events) != 1 || out.Events[0] != (ModeStuck{At: at(60), Since: at(0)}) {
		t.Fatalf("events = %+v", out.Events)
	}
	r.run(61, 600)
	if n := countEvents[ModeStuck](r.events); n != 1 {
		t.Errorf("ModeStuck emitted %d times", n)
	}
	if n := countEvents[SourceDegraded](r.events); n != 0 {
		t.Errorf("SourceDegraded emitted %d times", n)
	}
	for _, n := range []string{hwmonGPU, nvml} {
		if r.source(n).State != StateSwitching {
			t.Errorf("%s not switching", n)
		}
	}
	// A new stuck episode alerts again.
	r.setHost()
	r.step(601)
	r.setSwitching()
	r.run(602, 662)
	if n := countEvents[ModeStuck](r.events); n != 2 {
		t.Errorf("ModeStuck emitted %d times, want 2", n)
	}
}

func TestStartUpIsQuiet(t *testing.T) {
	r := newRig(t)
	r.errs[hwmonGPU] = plugin.ErrDeviceGone
	r.errs[nvml] = plugin.ErrReadTimeout
	r.run(100, 159)
	if n := countEvents[SourceDegraded](r.events); n != 0 {
		t.Fatal("degraded before the first grace")
	}
	r.step(160)
	if n := countEvents[SourceDegraded](r.events); n != 2 {
		t.Errorf("SourceDegraded emitted %d times, want 2", n)
	}
}

func TestMissingAndUnconfiguredResults(t *testing.T) {
	r := newRig(t)
	r.step(0)
	r.absent[nvml] = true
	out := r.tr.Step(at(1), append(r.results(1), Result{Source: "other", Sample: sample(1, "z", 1.0)}))
	if s := r.source(nvml); s.State != StateUnavailable || s.Reason != ReasonNoResult {
		t.Errorf("nvml = %+v", s)
	}
	if hasMetric(out, "z") || len(out.Samples) != 3 {
		t.Errorf("samples = %v", out.Samples)
	}
	if len(out.Status.Sources) != 4 {
		t.Errorf("sources = %d", len(out.Status.Sources))
	}
}

func TestEmptyResultsDoNotPanic(t *testing.T) {
	tr, _ := New(allSources, Options{})
	out := tr.Step(at(0), nil)
	if len(out.Samples) != 0 || len(out.Events) != 0 {
		t.Errorf("out = %+v", out)
	}
	for _, s := range out.Status.Sources {
		if s.Reason != ReasonNoResult {
			t.Errorf("%s = %+v", s.Name, s)
		}
	}
}

func TestOptionsDefaults(t *testing.T) {
	tr, err := New(allSources, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if tr.grace != 60*time.Second || tr.modeSource != "pcidriver" || len(tr.gpu) != 2 || !tr.gpu[hwmonGPU] || !tr.gpu[nvml] {
		t.Errorf("defaults = %+v", tr)
	}
}

func TestNewValidation(t *testing.T) {
	tests := []struct {
		name    string
		sources []string
		opt     Options
		ok      bool
	}{
		{"valid", allSources, Options{}, true},
		{"empty list is valid", nil, Options{}, true},
		{"empty name", []string{"a", ""}, Options{}, false},
		{"duplicate name", []string{"a", "b", "a"}, Options{}, false},
		{"negative grace", allSources, Options{Grace: -time.Second}, false},
		{"custom options", allSources, Options{Grace: time.Second, ModeSource: "x", GPUSources: []string{"nvml"}}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(tc.sources, tc.opt)
			if tc.ok && err != nil {
				t.Fatal(err)
			}
			if !tc.ok && !errors.Is(err, ErrBadOptions) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestUnconfiguredModeSourceKeepsHost(t *testing.T) {
	tr, err := New([]string{hwmonGPU, hwmonPSU}, Options{ModeSource: "elsewhere"})
	if err != nil {
		t.Fatal(err)
	}
	for s := 0; s < 5; s++ {
		out := tr.Step(at(s), []Result{
			{Source: "elsewhere", Sample: driverSample(s, 0, 1)},
			{Source: hwmonGPU, Sample: sample(s, "a", 1.0)},
		})
		if out.Status.Mode != ModeHost {
			t.Fatalf("mode = %v", out.Status.Mode)
		}
	}
}

func TestCustomOptions(t *testing.T) {
	tr, _ := New([]string{"a", "b", "mode"}, Options{Grace: 5 * time.Second, ModeSource: "mode", GPUSources: []string{"a"}})
	step := func(s int, vm bool) Output {
		v := driverSample(s, 1, 0)
		if vm {
			v = driverSample(s, 0, 1)
		}
		return tr.Step(at(s), []Result{
			{Source: "a", Err: plugin.ErrDeviceGone},
			{Source: "b", Err: plugin.ErrDeviceGone},
			{Source: "mode", Sample: v},
		})
	}
	var evs []Event
	for s := 0; s < 5; s++ {
		evs = append(evs, step(s, false).Events...)
	}
	if countEvents[SourceDegraded](evs) != 0 {
		t.Fatal("degraded before 5 s")
	}
	evs = append(evs, step(5, false).Events...)
	if countEvents[SourceDegraded](evs) != 2 {
		t.Errorf("events = %+v", evs)
	}
}

func TestBackwardsTimeIsIgnored(t *testing.T) {
	r := newRig(t)
	r.run(0, 10)
	before := r.tr.Status()
	r.errs[nvml] = plugin.ErrDeviceGone
	r.setSwitching()
	out := r.tr.Step(at(5), r.results(5))
	if len(out.Events) != 0 || len(out.Samples) != 0 {
		t.Errorf("out = %+v", out)
	}
	if !reflect.DeepEqual(r.tr.Status(), before) || !reflect.DeepEqual(out.Status, before) {
		t.Errorf("status changed: %+v", r.tr.Status())
	}
	// The same time as the last Step is accepted.
	out = r.tr.Step(at(10), r.results(10))
	if out.Status.Mode != ModeSwitching {
		t.Errorf("mode = %v", out.Status.Mode)
	}
}

func TestStatusIsACopy(t *testing.T) {
	r := newRig(t)
	r.step(0)
	st := r.tr.Status()
	st.Sources[0].State = StateSwitching
	st.Sources[0].Degraded = true
	if r.source(hwmonGPU).State != StateAvailable {
		t.Error("Status shares memory with the tracker")
	}
}

func TestStatusSortedByName(t *testing.T) {
	tr, _ := New([]string{"z", "b", "m"}, Options{})
	out := tr.Step(at(0), nil)
	var names []string
	for _, s := range out.Status.Sources {
		names = append(names, s.Name)
	}
	if !reflect.DeepEqual(names, []string{"b", "m", "z"}) {
		t.Errorf("names = %v", names)
	}
}

func TestDeterministic(t *testing.T) {
	run := func() []Output {
		r := newRig(t)
		var outs []Output
		for s := 0; s < 200; s++ {
			switch s {
			case 10:
				r.errs[hwmonGPU] = plugin.ErrDeviceGone
			case 50:
				r.setSwitching()
			case 80:
				r.setHost()
			case 100:
				delete(r.errs, hwmonGPU)
			case 120:
				r.setVM()
				r.errs[nvml] = plugin.ErrReadFailed
			}
			outs = append(outs, r.step(s))
		}
		return outs
	}
	if a, b := run(), run(); !reflect.DeepEqual(a, b) {
		t.Error("two trackers gave different outputs")
	}
}

func TestEventsCarryTheirTime(t *testing.T) {
	at5 := at(5)
	for _, e := range []Event{
		ModeChanged{At: at5}, SourceStateChanged{At: at5}, SourceDegraded{At: at5},
		SourceRestored{At: at5}, ModeStuck{At: at5},
	} {
		if !e.When().Equal(at5) {
			t.Errorf("%T.When() = %v", e, e.When())
		}
	}
}

// TestNeverInventsValues covers Rule 2: whatever the sequence, Samples holds
// only samples that a successful read returned.
func TestNeverInventsValues(t *testing.T) {
	r := newRig(t)
	errs := []error{nil, plugin.ErrDeviceGone, plugin.ErrReadTimeout, plugin.ErrReadFailed, plugin.ErrNotSupported}
	for s := 0; s < 500; s++ {
		for i, name := range allSources {
			if name == pcidrv {
				continue
			}
			r.errs[name] = errs[(s/7+i*3)%len(errs)]
		}
		switch (s / 40) % 3 {
		case 0:
			r.setHost()
		case 1:
			r.setSwitching()
		default:
			r.setVM()
		}
		out := r.step(s)
		for _, smp := range out.Samples {
			for k, v := range smp.Values {
				if v != 1 && k != plugin.MetricGPUDriverNVIDIA && k != plugin.MetricGPUDriverVFIOPCI {
					t.Fatalf("t=%d: invented %s=%v", s, k, v)
				}
			}
		}
		for _, st := range out.Status.Sources {
			if st.State != StateAvailable && hasMetric(out, st.Name+".value") {
				t.Fatalf("t=%d: %s has metrics but is %v", s, st.Name, st.State)
			}
		}
	}
}
