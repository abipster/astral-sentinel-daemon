package config

import (
	"fmt"
	"regexp"
)

// The file never holds a secret. A plugin block names the environment
// variable that holds it, in a key ending in _env at any depth (for example
// token_env: TG_TOKEN). The daemon reads environment variables only.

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
	// Path is the field path of the key, for example "outputs[2].token_env"
	// or "outputs[0].auth.token_env".
	Path string
	// Key is the key itself, for example "token_env".
	Key string
	// Var is the environment variable it names, for example "TG_TOKEN".
	Var string
}

// EnvRefs lists the *_env keys in every source, output and action block, at
// any depth, in file order. It reads only the variable names, not their values.
func EnvRefs(c *Config) []EnvRef {
	var out []EnvRef
	var scratch errs // Validate reports a block that cannot be inspected
	for i, b := range c.Sources {
		if b.Raw == nil {
			continue
		}
		refs, _ := inspectBlock(&scratch, index("sources", i), b)
		out = append(out, refs...)
	}
	for i, b := range c.Outputs {
		refs, _ := inspectBlock(&scratch, index("outputs", i), b)
		out = append(out, refs...)
	}
	for _, l := range c.Levels {
		for j, a := range l.Actions {
			refs, _ := inspectBlock(&scratch, index(field(field("levels", string(l.Name)), "actions"), j), a)
			out = append(out, refs...)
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

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validEnvName(s string) bool { return envNameRE.MatchString(s) }
