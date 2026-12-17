package loop

import "time"

// Clock tells the time and makes tickers. Tests inject a fake one.
type Clock interface {
	Now() time.Time
	NewTicker(d time.Duration) Ticker
}

// Ticker delivers the time at each period. Like time.Ticker, it drops ticks
// for a slow receiver.
type Ticker interface {
	C() <-chan time.Time
	Stop()
}

// realClock is the Clock of the wall time.
type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) NewTicker(d time.Duration) Ticker { return realTicker{time.NewTicker(d)} }

type realTicker struct{ t *time.Ticker }

func (r realTicker) C() <-chan time.Time { return r.t.C }

func (r realTicker) Stop() { r.t.Stop() }
