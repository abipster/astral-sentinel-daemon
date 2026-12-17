package plugin

// More kinds of Event, added with the event dispatcher.
const (
	// EventRecovery reports that a problem ended: a level went down, a lost
	// signal or source came back, or a latch was cleared. Outputs always get
	// it, whatever their min_level.
	EventRecovery EventKind = "recovery"
	// EventAlert reports a problem that is not a level change: a latch, a
	// power-off countdown, a lost signal or a degraded source.
	EventAlert EventKind = "alert"
)
