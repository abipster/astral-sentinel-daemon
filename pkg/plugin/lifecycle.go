package plugin

import "context"

// Starter is implemented by a plugin that needs to start work, such as
// opening a listener. The host calls Start once, after every plugin is built.
type Starter interface {
	Start(ctx context.Context) error
}

// HealthChecker is implemented by a plugin that can report its own health.
// Health returns nil when the plugin is healthy.
type HealthChecker interface {
	Health() error
}
