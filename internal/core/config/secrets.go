package config

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The file never holds a secret. A plugin block names the environment
// variable that holds it, in a key ending in _env (for example token_env:
// TG_TOKEN). The daemon reads environment variables only.

// LookupFunc reads an environment variable. os.LookupEnv is one.
type LookupFunc func(name string) (string, bool)

// Secret reads the secret held by the environment variable name. An unset or
// empty variable is an error. The error names the variable, never a value.
func Secret(lookup LookupFunc, name string) (string, error) {
	v, ok := lookup(name)
	switch {
	case !ok:
		return "", fmt.Errorf("environment variable %s is not set", name)
	case v == "":
		return "", fmt.Errorf("environment variable %s is empty", name)
	}
	return v, nil
}

// EnvRef is one *_env key in a plugin block.
type EnvRef struct {
	// Path is the field path of the key, for example "outputs[2].token_env".
	Path string
	// Key is the key in the block, for example "token_env".
	Key string
	// Var is the environment variable it names, for example "TG_TOKEN".
	Var string
}

// EnvRefs lists the *_env keys in every output and action block, in file
// order. It reads only the variable names, not their values.
func EnvRefs(c *Config) []EnvRef {
	var out []EnvRef
	add := func(path string, b RawBlock) {
		refs, _ := envRefs(b) // Validate reports a block that does not decode
		for _, r := range refs {
			r.Path = field(path, r.Key)
			out = append(out, r)
		}
	}
	for i, b := range c.Outputs {
		add(index("outputs", i), b)
	}
	for _, l := range c.Levels {
		for j, a := range l.Actions {
			add(index(field(field("levels", string(l.Name)), "actions"), j), a)
		}
	}
	return out
}

// CheckSecrets checks that every environment variable the config names is
// set and not empty. It reads each value and drops it: nothing is kept, and
// the error names the field and the variable only.
func CheckSecrets(c *Config, lookup LookupFunc) error {
	var e errs
	for _, r := range EnvRefs(c) {
		if _, err := Secret(lookup, r.Var); err != nil {
			e.add(r.Path, 0, "%v", err)
		}
	}
	return e.err()
}

// envRefs reads the top-level *_env keys of a block, sorted by key. A value
// that is not a string is returned with an empty Var, which Validate reports.
func envRefs(b RawBlock) ([]EnvRef, error) {
	var m map[string]any
	if err := yaml.Unmarshal(b.Raw, &m); err != nil {
		return nil, fmt.Errorf("plugin block does not decode: %v", err)
	}
	if t, _ := m["type"].(string); t != b.Type {
		return nil, fmt.Errorf("plugin block type %q does not match %q", t, b.Type)
	}
	var refs []EnvRef
	for k, v := range m {
		if !strings.HasSuffix(k, "_env") {
			continue
		}
		name, _ := v.(string)
		refs = append(refs, EnvRef{Key: k, Var: name})
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Key < refs[j].Key })
	return refs, nil
}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validEnvName(s string) bool { return envNameRE.MatchString(s) }
