package plugin_test

import (
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

type recordingSink struct{ got []plugin.Snapshot }

func (r *recordingSink) Observe(s plugin.Snapshot) { r.got = append(r.got, s) }

// TestSampleSink_Compiles checks the interface can be implemented and that a
// Snapshot carries what a sink needs.
func TestSampleSink_Compiles(t *testing.T) {
	var s plugin.SampleSink = &recordingSink{}
	s.Observe(plugin.Snapshot{At: time.Unix(1, 0), Values: map[string]float64{"gpu.power": 1}})
	if r := s.(*recordingSink); len(r.got) != 1 || r.got[0].Values["gpu.power"] != 1 {
		t.Fatalf("got %+v", r.got)
	}
}
