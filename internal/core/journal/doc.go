// Package journal writes one structured line per policy breach and recovery,
// per power-off step and per failed action, so an operator can read the trip
// history with journalctl.
//
// Each line is a slog text record (logfmt) prefixed with its journald
// priority, for example "<3>msg=breach direction=escalate ...". The journal
// has no time and no level attribute: journald stamps both.
//
// Record and ActionFailed never block the caller: they hand the line to a
// bounded queue and a writer goroutine writes it. When the queue is full the
// line is dropped and counted. Before the next line is written after the
// drops, the journal writes msg=journal_dropped with the count. The journal logs only whitelisted field values (see
// fields.go): never a plugin block, an environment variable, or an error text.
package journal
