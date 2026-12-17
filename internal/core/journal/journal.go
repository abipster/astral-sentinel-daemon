package journal

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
	"github.com/abipster/astral-sentinel-daemon/internal/core/policy"
)

// queueSize is how many lines wait for the writer before Record drops.
const queueSize = 256

// ActionFailed reports that applying or reverting an action failed or timed
// out. The executor (AST-14) sends it. It carries the kind of the error, never
// its message.
type ActionFailed struct {
	At     time.Time
	Level  config.LevelName
	Action string // action type name, e.g. proxmox_stop
	Phase  string // apply | revert
	Kind   string // typed error kind (AST-9), or "other"
}

// Journal writes one line per event. Record and ActionFailed never block.
type Journal struct {
	cfg     *config.Config
	handler slog.Handler
	queue   chan slog.Record
	dropped atomic.Int64 // lines dropped because the queue was full
	// writeErrs counts failed writes to the output. A failed write is not
	// retried.
	writeErrs atomic.Int64
	// mu guards closed, and orders the send in enqueue against Close.
	mu        sync.RWMutex
	closed    bool
	closeOnce sync.Once
	done      chan struct{}
	exited    chan struct{}
}

// New starts a journal that writes to w. The writer goroutine runs until
// Close. New panics on a nil config or writer: both are programming errors.
func New(cfg *config.Config, w io.Writer) *Journal {
	if cfg == nil {
		panic("journal: nil config")
	}
	if w == nil {
		panic("journal: nil writer")
	}
	j := &Journal{
		cfg:     cfg,
		handler: newLineHandler(w),
		queue:   make(chan slog.Record, queueSize),
		done:    make(chan struct{}),
		exited:  make(chan struct{}),
	}
	go j.run()
	return j
}

// Record writes the line for a policy event. Events that have no line
// (Recovered, whose step is folded into the recovery line) are ignored.
func (j *Journal) Record(ev policy.Event) {
	if r, ok := j.describe(ev); ok {
		j.enqueue(r)
	}
}

// ActionFailed writes the line for a failed action.
func (j *Journal) ActionFailed(f ActionFailed) {
	kind := f.Kind
	if kind == "" {
		kind = "other"
	}
	j.enqueue(newRecord(Priority(f.Level), "action_failed",
		slog.String(keyAction, f.Action),
		slog.String(keyPhase, f.Phase),
		slog.String(keyKind, kind),
	))
}

// Close stops the journal and waits until the queued lines are written or ctx
// is done. After Close, Record and ActionFailed drop their lines and count
// them in the dropped counter.
func (j *Journal) Close(ctx context.Context) error {
	j.closeOnce.Do(func() {
		j.mu.Lock()
		j.closed = true
		j.mu.Unlock()
		close(j.done)
	})
	select {
	case <-j.exited:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// enqueue hands a line to the writer without blocking. A full queue, or a
// journal already closed, drops the line and counts it. The read lock makes the
// closed check and the send one step, so Close, which sets closed under the
// write lock, sees every line that was queued before it returns.
func (j *Journal) enqueue(r slog.Record) {
	j.mu.RLock()
	defer j.mu.RUnlock()
	if j.closed {
		j.dropped.Add(1)
		return
	}
	select {
	case j.queue <- r:
	default:
		j.dropped.Add(1)
	}
}

// run is the writer goroutine. It is the only caller of the handler.
func (j *Journal) run() {
	defer close(j.exited)
	for {
		select {
		case r := <-j.queue:
			j.write(r)
		case <-j.done:
			j.drain()
			return
		}
	}
}

// drain writes the lines still queued when Close is called.
func (j *Journal) drain() {
	for {
		select {
		case r := <-j.queue:
			j.write(r)
		default:
			j.flushDropped()
			return
		}
	}
}

// write writes one line, after the count of dropped lines if there is one.
func (j *Journal) write(r slog.Record) {
	j.flushDropped()
	j.emit(r)
}

// flushDropped writes the journal_dropped line when lines were dropped since
// the last one.
func (j *Journal) flushDropped() {
	if n := j.dropped.Swap(0); n > 0 {
		j.emit(newRecord(prioWarning, "journal_dropped", slog.Int64(keyCount, n)))
	}
}

// emit hands one line to the handler. A write error is counted and not
// retried.
func (j *Journal) emit(r slog.Record) {
	if err := j.handler.Handle(context.Background(), r); err != nil {
		j.writeErrs.Add(1)
	}
}

// describe builds the line for a policy event. It reports false for an event
// that has no line.
func (j *Journal) describe(ev policy.Event) (slog.Record, bool) {
	switch e := ev.(type) {
	case policy.LevelChanged:
		return j.levelLine(e), true
	case policy.Latched:
		return newRecord(prioCritical, "latched",
			slog.Int(keyTrips, e.Trips),
			slog.String(keyWindow, durText(e.Window)),
		), true
	case policy.LatchCleared:
		return newRecord(prioNotice, "latch_cleared"), true
	case policy.PoweroffStart:
		return newRecord(prioAlert, "poweroff_start",
			slog.String(keyCountdown, durText(e.Countdown)),
			slog.Bool(keyHardTrip, e.HardTrip),
			slog.Bool(keyArmed, e.Armed),
			slog.String(keyRule, ruleText(e.Rule)),
		), true
	case policy.PoweroffAbort:
		return newRecord(prioNotice, "poweroff_abort",
			slog.String(keyReason, e.Reason),
		), true
	case policy.SignalLost:
		return newRecord(prioWarning, "signal_lost",
			slog.String(keyMetric, strings.Join(e.Metrics, ",")),
		), true
	case policy.SignalRestored:
		return newRecord(prioInfo, "signal_restored",
			slog.String(keyMetric, strings.Join(e.Metrics, ",")),
		), true
	}
	// Recovered is folded into the recovery line; any other value has no line.
	return slog.Record{}, false
}

// levelLine builds the breach line of an escalation or the recovery line of a
// step down. Its priority is the priority of the level it enters.
func (j *Journal) levelLine(e policy.LevelChanged) slog.Record {
	attrs := []slog.Attr{
		slog.String(keyDirection, string(e.Direction)),
		slog.String(keyFrom, string(e.From)),
		slog.String(keyTo, string(e.To)),
	}
	if e.Metric != "" {
		attrs = append(attrs,
			slog.String(keyMetric, e.Metric),
			slog.String(keyValue, floatText(e.Value)),
		)
	}
	if e.Rule != nil {
		attrs = append(attrs, slog.String(keyRule, ruleText(*e.Rule)))
	}

	msg := "breach"
	var names []string
	if e.Direction == policy.Recover {
		msg = "recovery"
		// A step down reverts the levels above To, highest first.
		names = j.actionsBetween(e.To, e.From, true)
	} else {
		names = j.actionsBetween(e.From, e.To, false)
	}
	attrs = append(attrs, slog.String(keyActions, actionsText(names)))
	return newRecord(Priority(e.To), msg, attrs...)
}

// actionsBetween returns the action type names of the levels in (from, to],
// in run order. When revert is set it returns them in revert order, which is
// the reverse of run order.
func (j *Journal) actionsBetween(from, to config.LevelName, revert bool) []string {
	var names []string
	for _, l := range config.LevelOrder {
		if l.Rank() <= from.Rank() || l.Rank() > to.Rank() {
			continue
		}
		lvl, ok := j.cfg.Levels.Get(l)
		if !ok {
			continue
		}
		for _, a := range lvl.Actions {
			names = append(names, a.Type)
		}
	}
	if revert {
		for i, k := 0, len(names)-1; i < k; i, k = i+1, k-1 {
			names[i], names[k] = names[k], names[i]
		}
	}
	return names
}

// newRecord builds a line record. The journald priority travels as the slog
// level, so the handler can read it back.
func newRecord(prio int, msg string, attrs ...slog.Attr) slog.Record {
	r := slog.NewRecord(time.Time{}, slog.Level(prio), msg, 0)
	r.AddAttrs(attrs...)
	return r
}

// lineHandler is the slog.Handler that writes each record as one logfmt line,
// prefixed with its journald priority, in one Write call. It keeps no state, so
// WithAttrs and WithGroup return it unchanged: the journal never adds attributes
// to a logger.
type lineHandler struct {
	w io.Writer
}

func newLineHandler(w io.Writer) lineHandler {
	return lineHandler{w: w}
}

// Enabled reports true: every line the journal builds is written.
func (h lineHandler) Enabled(context.Context, slog.Level) bool { return true }

// Handle writes the record as "<N>" followed by the logfmt line.
func (h lineHandler) Handle(ctx context.Context, r slog.Record) error {
	var buf bytes.Buffer
	buf.WriteString("<" + strconv.Itoa(int(r.Level)) + ">")
	text := slog.NewTextHandler(&buf, &slog.HandlerOptions{ReplaceAttr: dropTimeAndLevel})
	if err := text.Handle(ctx, r); err != nil {
		return err
	}
	_, err := h.w.Write(buf.Bytes())
	return err
}

// WithAttrs returns the handler unchanged. See lineHandler.
func (h lineHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

// WithGroup returns the handler unchanged. See lineHandler.
func (h lineHandler) WithGroup(string) slog.Handler { return h }

// dropTimeAndLevel removes the time and level attributes: journald stamps the
// time and carries the priority in the prefix.
func dropTimeAndLevel(_ []string, a slog.Attr) slog.Attr {
	if a.Key == slog.TimeKey || a.Key == slog.LevelKey {
		return slog.Attr{}
	}
	return a
}
