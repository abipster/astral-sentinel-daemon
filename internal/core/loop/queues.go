package loop

import (
	"sync"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/availability"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
)

// dispatchItem is one batch of events for the dispatcher.
type dispatchItem struct {
	seq uint64
	now time.Time
	evs []any
}

// executeItem is one batch of engine events for the executor. If the same
// batch went to the dispatcher, waitDispatch is set: the executor goroutine
// waits for the dispatcher first (Rule 3), at most until notifyBy.
type executeItem struct {
	seq          uint64
	waitDispatch bool
	notifyBy     time.Time // real time
	evs          []policy.Event
}

// fanOutLocked hands the events of one step to the journal, the dispatcher
// and the executor, without blocking. engMu must be held, so the batches
// keep the engine's order.
func (l *Loop) fanOutLocked(now time.Time, avEvents []availability.Event, evs []policy.Event) {
	if len(avEvents) == 0 && len(evs) == 0 {
		return
	}
	if l.closed {
		l.countDropped(len(avEvents) + len(evs))
		l.log.Warn("loop: shutting down, events dropped", "events", len(avEvents)+len(evs))
		return
	}
	for _, ev := range evs {
		l.record(ev)
	}
	l.seq++
	all := make([]any, 0, len(avEvents)+len(evs))
	for _, ev := range avEvents {
		all = append(all, ev)
	}
	for _, ev := range evs {
		all = append(all, ev)
	}
	queued := false
	select {
	case l.dispatchQ <- dispatchItem{seq: l.seq, now: now, evs: all}:
		queued = true
	default:
		l.countDropped(len(all))
		l.log.Error("loop: the dispatcher queue is full, events dropped", "events", len(all))
	}
	if len(evs) == 0 {
		return
	}
	item := executeItem{seq: l.seq, waitDispatch: queued, notifyBy: time.Now().Add(l.opt.NotifyWait), evs: evs}
	select {
	case l.executeQ <- item:
	default:
		l.countDropped(len(evs))
		l.log.Error("loop: the executor queue is full, events dropped", "events", len(evs))
	}
}

// record gives ev to the journal. A panic is logged, never passed on.
func (l *Loop) record(ev policy.Event) {
	if l.opt.Journal == nil {
		return
	}
	defer l.recoverAs("journal")
	l.opt.Journal.Record(ev)
}

func (l *Loop) countDropped(n int) {
	l.statsMu.Lock()
	l.stats.DroppedEvents += uint64(n)
	l.statsMu.Unlock()
}

// runDispatcher hands each batch to the dispatcher, then marks it handled.
func (l *Loop) runDispatcher() {
	defer close(l.dispatchDone)
	for it := range l.dispatchQ {
		l.dispatch(it)
		l.dispatched.advance(it.seq)
	}
}

func (l *Loop) dispatch(it dispatchItem) {
	defer l.recoverAs("dispatcher")
	l.dsp.Dispatch(it.now, it.evs...)
}

// runExecutor hands each batch to the executor once the dispatcher handled
// it, or once its notify wait is over.
func (l *Loop) runExecutor() {
	defer close(l.executeDone)
	for it := range l.executeQ {
		if it.waitDispatch && !l.dispatched.wait(it.seq, it.notifyBy) {
			l.log.Warn("loop: the dispatcher is slow, acting without waiting for it", "batch", it.seq)
		}
		for _, ev := range it.evs {
			l.submit(ev)
		}
	}
}

func (l *Loop) submit(ev policy.Event) {
	defer l.recoverAs("executor")
	l.exe.Submit(ev)
}

// recoverAs logs a panic of a consumer and swallows it.
func (l *Loop) recoverAs(who string) {
	if r := recover(); r != nil {
		l.log.Error("loop: a consumer panicked", "consumer", who, "panic", r)
	}
}

// progress is the highest batch the dispatcher has handled.
type progress struct {
	mu   sync.Mutex
	seq  uint64
	next chan struct{} // closed and replaced on every advance
}

func newProgress() *progress { return &progress{next: make(chan struct{})} }

func (p *progress) advance(seq uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if seq > p.seq {
		p.seq = seq
	}
	close(p.next)
	p.next = make(chan struct{})
}

// wait reports whether batch seq was handled before the real time by.
func (p *progress) wait(seq uint64, by time.Time) bool {
	timer := time.NewTimer(time.Until(by))
	defer timer.Stop()
	for {
		p.mu.Lock()
		done, next := p.seq >= seq, p.next
		p.mu.Unlock()
		if done {
			return true
		}
		select {
		case <-next:
		case <-timer.C:
			return false
		}
	}
}
