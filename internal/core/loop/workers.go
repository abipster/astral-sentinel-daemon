package loop

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/availability"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// worker is the long-lived goroutine of one source. Only the loop goroutine
// touches busy.
type worker struct {
	src  plugin.Source
	name string
	req  chan readReq // 1 slot: a worker has at most one read in flight
	busy bool
}

// readReq asks a worker for one read.
type readReq struct {
	ctx   context.Context
	round uint64
}

// readResp is a worker's answer to a readReq.
type readResp struct {
	idx    int
	round  uint64
	sample plugin.Sample
	err    error
}

// run reads once per request until req is closed. results has room for
// every worker's answer, so a worker never blocks on it.
func (w *worker) run(idx int, results chan<- readResp) {
	for r := range w.req {
		s, err := safeRead(r.ctx, w.src)
		if err != nil {
			s = plugin.Sample{}
		}
		results <- readResp{idx: idx, round: r.round, sample: s, err: err}
	}
}

// safeRead calls Read and turns a panic into ErrReadFailed.
func safeRead(ctx context.Context, src plugin.Source) (s plugin.Sample, err error) {
	defer func() {
		if recover() != nil {
			s, err = plugin.Sample{}, fmt.Errorf("source %q panicked: %w", src.Name(), plugin.ErrReadFailed)
		}
	}()
	return src.Read(ctx)
}

func timeoutErr(name string) error {
	return fmt.Errorf("source %q: %w", name, plugin.ErrReadTimeout)
}

// readRound asks every idle worker for a read and waits for the answers, at
// most deadline. A worker still busy with an earlier read is not asked
// again: its result is ErrReadTimeout, as is a missing answer. An answer
// from an earlier round is dropped, never used. It runs on the loop
// goroutine only.
func (l *Loop) readRound(deadline time.Duration) []availability.Result {
	l.round++
	l.drainLate()

	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	results := make([]availability.Result, len(l.workers))
	answered := make([]bool, len(l.workers))
	pending := 0
	for i, w := range l.workers {
		results[i].Source = w.name
		if w.busy {
			continue
		}
		w.busy = true
		w.req <- readReq{ctx: ctx, round: l.round}
		pending++
	}

	timer := time.NewTimer(deadline)
	defer timer.Stop()
	for pending > 0 {
		select {
		case r := <-l.results:
			l.workers[r.idx].busy = false
			if r.round != l.round {
				continue // late: its round is over
			}
			results[r.idx].Sample, results[r.idx].Err = r.sample, r.err
			answered[r.idx] = true
			pending--
		case <-timer.C:
			pending = 0
		}
	}
	for i := range results {
		if !answered[i] {
			results[i].Sample, results[i].Err = plugin.Sample{}, timeoutErr(l.workers[i].name)
		}
	}
	l.countReads(results)
	return results
}

// drainLate takes the answers that arrived after their round, so their
// workers can be asked again.
func (l *Loop) drainLate() {
	for {
		select {
		case r := <-l.results:
			l.workers[r.idx].busy = false
		default:
			return
		}
	}
}

// countReads adds the failed reads to the source counters.
func (l *Loop) countReads(results []availability.Result) {
	l.statsMu.Lock()
	defer l.statsMu.Unlock()
	for i, r := range results {
		switch {
		case r.Err == nil:
		case errors.Is(r.Err, plugin.ErrReadTimeout):
			l.stats.Sources[i].Timeouts++
		default:
			l.stats.Sources[i].Errors++
		}
	}
}

// liveReq asks the loop goroutine for an extra read round.
type liveReq struct {
	ctx   context.Context
	reply chan policy.Readings
}
