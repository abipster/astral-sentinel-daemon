package config

import (
	"bytes"
	_ "embed"
)

// presetYAML is the default preset. examples/astral-sentinel.yaml is a copy,
// kept identical by a test.
//
//go:embed preset.yaml
var presetYAML []byte

// Preset returns the default preset file, as embedded in the binary.
func Preset() []byte {
	return bytes.Clone(presetYAML)
}

// LoadPreset parses the default preset through Parse, the same path as a
// user file.
func LoadPreset() (*Config, error) {
	return Parse(bytes.NewReader(presetYAML))
}
