package plugin

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"sort"
	"sync"

	"go.yaml.in/yaml/v3"
)

// OutputConfig is what an output factory gets from the daemon.
type OutputConfig struct {
	// Name is the registered name, for example "prometheus".
	Name string
	// Raw is the block as YAML, type key included.
	Raw []byte
}

// ActionConfig is what an action factory gets from the daemon.
type ActionConfig struct {
	// Name is the registered name, for example "gpu_power_limit".
	Name string
	// Raw is the block as YAML, type key included.
	Raw []byte
}

// Env is what the daemon gives a plugin from its surroundings. Secrets reach
// a plugin only through Lookup: the config names a variable, never a value.
type Env struct {
	// Lookup reads an environment variable, like os.LookupEnv.
	Lookup func(name string) (string, bool)
	// Logger is the plugin's logger.
	Logger *slog.Logger
}

// OutputFactory builds an Output from its config.
type OutputFactory func(cfg OutputConfig, env Env) (Output, error)

// ActionFactory builds an Action from its config.
type ActionFactory func(cfg ActionConfig, env Env) (Action, error)

var (
	pluginMu sync.Mutex
	outputs  = map[string]OutputFactory{}
	actions  = map[string]ActionFactory{}
)

// RegisterOutput registers an output factory under name. It is meant to be
// called from init. It panics on an empty name, a nil factory or a name that
// is already registered.
func RegisterOutput(name string, f OutputFactory) {
	register("RegisterOutput", outputs, name, f, f == nil)
}

// LookupOutput returns the factory registered under name.
func LookupOutput(name string) (OutputFactory, bool) {
	pluginMu.Lock()
	defer pluginMu.Unlock()
	f, ok := outputs[name]
	return f, ok
}

// OutputNames returns the registered output names, sorted.
func OutputNames() []string { return names(outputs) }

// RegisterAction registers an action factory under name. It is meant to be
// called from init. It panics on an empty name, a nil factory or a name that
// is already registered.
func RegisterAction(name string, f ActionFactory) {
	register("RegisterAction", actions, name, f, f == nil)
}

// LookupAction returns the factory registered under name.
func LookupAction(name string) (ActionFactory, bool) {
	pluginMu.Lock()
	defer pluginMu.Unlock()
	f, ok := actions[name]
	return f, ok
}

// ActionNames returns the registered action names, sorted.
func ActionNames() []string { return names(actions) }

func register[F any](fn string, m map[string]F, name string, f F, isNil bool) {
	if name == "" {
		panic("plugin: " + fn + " with an empty name")
	}
	if isNil {
		panic("plugin: " + fn + " " + name + " with a nil factory")
	}
	pluginMu.Lock()
	defer pluginMu.Unlock()
	if _, dup := m[name]; dup {
		panic("plugin: " + fn + " called twice for " + name)
	}
	m[name] = f
}

func names[F any](m map[string]F) []string {
	pluginMu.Lock()
	defer pluginMu.Unlock()
	out := make([]string, 0, len(m))
	for n := range m {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// DecodeOptions decodes the YAML block raw into v. Decoding is strict: an
// unknown key is an error that names the key. The type key is ignored, so a
// block can be decoded as it was written. An empty raw leaves v as it is.
func DecodeOptions(raw []byte, v any) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return errors.New("invalid options: not valid YAML")
	}
	if len(doc.Content) == 0 {
		return nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return errors.New("invalid options: must be a mapping of keys to values")
	}
	stripKey(root, "type")
	dec := yaml.NewDecoder(bytes.NewReader(mustEncode(root)))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// stripKey removes a top-level key from a mapping node.
func stripKey(n *yaml.Node, key string) {
	out := n.Content[:0]
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value != key {
			out = append(out, n.Content[i], n.Content[i+1])
		}
	}
	n.Content = out
}

func mustEncode(n *yaml.Node) []byte {
	b, err := yaml.Marshal(n)
	if err != nil {
		panic("plugin: cannot encode a YAML node: " + err.Error())
	}
	return b
}
