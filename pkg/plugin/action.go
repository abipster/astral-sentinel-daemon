package plugin

import "context"

// Request asks an action to act.
type Request struct {
	// Level is the level number that triggered the action.
	Level int
	// LevelName is the name of Level.
	LevelName string
	// DryRun asks the action to change nothing and only report what it
	// would do.
	DryRun bool
	// Reason says why the action runs.
	Reason string
}

// State is opaque, plugin-defined data that an action saves in Apply and gets
// back in Revert. It must round-trip unchanged.
type State []byte

// Result is what Apply reports.
type Result struct {
	// Summary is human text. In a dry run it says what would be done.
	Summary string
	// Saved holds the prior values for Revert. It is nil in a dry run.
	Saved State
}

// Action changes the host to protect it, and can undo the change.
type Action interface {
	// Name is the registered name of the action.
	Name() string
	// Apply carries out the action. With req.DryRun it changes nothing and
	// returns a nil Saved.
	Apply(ctx context.Context, req Request) (Result, error)
	// Revert restores the values in saved, which came from Result.Saved. The
	// daemon also calls it on start, to restore what a previous run saved.
	Revert(ctx context.Context, saved State) error
	// Close releases what the action holds.
	Close() error
}
