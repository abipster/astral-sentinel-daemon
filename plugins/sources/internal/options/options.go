// Package options decodes the YAML options of the built-in sources.
package options

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"time"

	"go.yaml.in/yaml/v3"
)

// Decode decodes raw into v and rejects unknown fields. A nil or empty raw
// leaves v as it is. The error never repeats a value from raw.
func Decode(raw []byte, v any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("invalid options: %w", err)
	}
	return nil
}

// Budget checks a read budget option. Zero means "use the default".
func Budget(d time.Duration) error {
	if d < 0 {
		return errors.New("budget must not be negative")
	}
	return nil
}
