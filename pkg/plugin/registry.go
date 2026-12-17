package plugin

import (
	"sort"
	"sync"
)

// SourceConfig is what a source factory gets from the daemon.
type SourceConfig struct {
	// Name is the registered name, for example "hwmon".
	Name string
	// Raw holds the source's options as YAML, which the source decodes
	// itself. It is nil for a bare name.
	Raw []byte
}

// SourceFactory builds a Source from its config.
type SourceFactory func(cfg SourceConfig) (Source, error)

var (
	mu      sync.Mutex
	sources = map[string]SourceFactory{}
)

// RegisterSource registers a source factory under name. It is meant to be
// called from init. It panics on an empty name, a nil factory or a name that
// is already registered.
func RegisterSource(name string, f SourceFactory) {
	if name == "" {
		panic("plugin: RegisterSource with an empty name")
	}
	if f == nil {
		panic("plugin: RegisterSource " + name + " with a nil factory")
	}
	mu.Lock()
	defer mu.Unlock()
	if _, dup := sources[name]; dup {
		panic("plugin: RegisterSource called twice for " + name)
	}
	sources[name] = f
}

// LookupSource returns the factory registered under name.
func LookupSource(name string) (SourceFactory, bool) {
	mu.Lock()
	defer mu.Unlock()
	f, ok := sources[name]
	return f, ok
}

// SourceNames returns the registered source names, sorted.
func SourceNames() []string {
	mu.Lock()
	defer mu.Unlock()
	names := make([]string, 0, len(sources))
	for n := range sources {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
