// Package api is the local control API: a small HTTP+JSON server on a unix
// socket. It reads a status snapshot through StatusProvider and cancels a
// power-off countdown through Canceler, so it never touches the sampling loop.
package api

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"time"
)

// Status is one point-in-time snapshot, produced by the loop.
type Status struct {
	// At is when the snapshot was taken.
	At time.Time
	// Level is 0 (ok) to 5 (poweroff).
	Level int
	// LevelName is the name of Level, such as "ok" or "poweroff".
	LevelName string
	// Mode is the availability mode, as named by the availability package.
	Mode    string
	Latched bool
	// Countdown is nil when no power-off countdown runs.
	Countdown *Countdown
	// Sources lists the sources in config order.
	Sources []SourceStatus
	// Values holds the last known value per available metric. An unknown
	// metric is absent, never 0.
	Values map[string]float64
}

// Countdown describes a running power-off countdown.
type Countdown struct {
	Deadline time.Time
	Total    time.Duration
	HardTrip bool
	// Armed is false for a dry-run countdown.
	Armed bool
	Rule  string
}

// SourceStatus is the state of one source.
type SourceStatus struct {
	Name   string
	State  string
	Reason string
}

// StatusProvider returns the current snapshot. It must return a copy and
// never block.
type StatusProvider interface {
	Status() Status
}

// CancelResult is the outcome of a cancel request.
type CancelResult string

// The possible cancel results.
const (
	Cancelled   CancelResult = "cancelled"
	NoCountdown CancelResult = "no_countdown"
)

// Canceler cancels a running power-off countdown.
type Canceler interface {
	// CancelPoweroff cancels a running countdown. With none running it
	// returns NoCountdown and a nil error. It is idempotent.
	CancelPoweroff(ctx context.Context, reason string) (CancelResult, error)
}

// Store holds the latest Status for a StatusProvider. Set and Status are safe
// for concurrent use and never block. The zero value is ready to use.
type Store struct {
	p atomic.Pointer[Status]
}

// Set replaces the snapshot. Readers share the Sources slice, the Values map
// and the Countdown pointer of st, so the caller must not modify them
// afterwards.
func (s *Store) Set(st Status) {
	s.p.Store(&st)
}

// Status returns the latest snapshot, or a level 0 "ok" status when Set was
// never called.
func (s *Store) Status() Status {
	if st := s.p.Load(); st != nil {
		return *st
	}
	return Status{LevelName: "ok"}
}

// Defaults for Options.
const (
	DefaultSocketPath        = "/run/astral-sentinel/control.sock"
	DefaultSocketMode        = os.FileMode(0o660)
	DefaultCancelTimeout     = 2 * time.Second
	DefaultReadHeaderTimeout = 5 * time.Second
	DefaultShutdownTimeout   = 2 * time.Second
)

// Options configures a Server. A zero field takes its default.
type Options struct {
	SocketPath        string
	SocketMode        os.FileMode
	CancelTimeout     time.Duration
	ReadHeaderTimeout time.Duration
	ShutdownTimeout   time.Duration
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

// ErrBadOptions is returned by New for a nil provider or canceler, or a
// negative duration.
var ErrBadOptions = errors.New("api: bad options")

func (o Options) withDefaults() Options {
	if o.SocketPath == "" {
		o.SocketPath = DefaultSocketPath
	}
	if o.SocketMode == 0 {
		o.SocketMode = DefaultSocketMode
	}
	if o.CancelTimeout == 0 {
		o.CancelTimeout = DefaultCancelTimeout
	}
	if o.ReadHeaderTimeout == 0 {
		o.ReadHeaderTimeout = DefaultReadHeaderTimeout
	}
	if o.ShutdownTimeout == 0 {
		o.ShutdownTimeout = DefaultShutdownTimeout
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}
