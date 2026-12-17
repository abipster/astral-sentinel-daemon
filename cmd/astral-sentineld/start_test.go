package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/loop/looptest"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
)

// TestDaemon_FailedStartCleansUp: when the host or the executor cannot
// start, run stops what already started and closes the journal.
func TestDaemon_FailedStartCleansUp(t *testing.T) {
	tests := []struct {
		name    string
		breakIt func(d *daemon)
	}{
		{"host", func(d *daemon) { _ = d.host.Stop(context.Background()) }},
		{"executor", func(d *daemon) { _ = d.exe.Shutdown(context.Background()) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := validConfig(t)
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			cfg, err := config.Parse(f)
			if err != nil {
				t.Fatal(err)
			}
			journal := &safeBuffer{}
			dir, err := os.MkdirTemp("", "st") // short: unix socket paths are limited
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			d, err := buildDaemon(cfg, noEnv, daemonDeps{
				clock: looptest.NewClock(time.Unix(0, 0)), notifier: &looptest.Notifier{},
				socketPath: filepath.Join(dir, "c.sock"),
				log:        slog.New(slog.NewTextHandler(io.Discard, nil)), journal: journal,
			})
			if err != nil {
				t.Fatal(err)
			}
			tt.breakIt(d)

			if err := d.run(context.Background(), func() { t.Error("started called") }); err == nil {
				t.Fatal("run = nil, want the start error")
			}
			if err := d.host.Start(context.Background()); err == nil {
				t.Error("the host still runs after the failed start")
			}
			d.journal.Record(policy.PoweroffAbort{At: time.Unix(1, 0), Reason: policy.ReasonCancelled})
			if looptest.WaitFor(200*time.Millisecond, func() bool { return journal.String() != "" }) {
				t.Errorf("the journal still writes after the failed start: %q", journal.String())
			}
		})
	}
}
