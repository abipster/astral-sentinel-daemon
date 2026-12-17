package config

import (
	"errors"
	"time"

	"go.yaml.in/yaml/v3"
)

// TimeoutKey is the key of an action block that sets how long one call to
// the action may take. It belongs to the plugin host, not to the action.
const TimeoutKey = "timeout"

// SplitTimeout takes the timeout key out of an action block. It returns the
// timeout, or 0 when the block has none, and the block without the key, which
// is raw itself when there is no key. The error is for a value that is not a
// duration greater than 0, and never repeats the value.
func SplitTimeout(raw []byte) (time.Duration, []byte, error) {
	var doc yaml.Node
	if yaml.Unmarshal(raw, &doc) != nil || len(doc.Content) == 0 {
		return 0, raw, nil // the block is reported elsewhere
	}
	m := resolve(doc.Content[0])
	if m.Kind != yaml.MappingNode {
		return 0, raw, nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k := resolve(m.Content[i]); k.Kind != yaml.ScalarNode || k.Value != TimeoutKey {
			continue
		}
		v := resolve(m.Content[i+1])
		d, err := time.ParseDuration(v.Value)
		if v.Kind != yaml.ScalarNode || err != nil || d <= 0 {
			return 0, raw, errors.New("must be a duration greater than 0, such as 10s")
		}
		m.Content = append(m.Content[:i:i], m.Content[i+2:]...)
		rest, err := yaml.Marshal(m)
		if err != nil {
			return 0, raw, errors.New("the plugin block is not valid YAML")
		}
		return d, rest, nil
	}
	return 0, raw, nil
}
