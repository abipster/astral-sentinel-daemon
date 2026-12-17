// Package options decodes the YAML options of the built-in sources.
package options

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Decode decodes raw into v and rejects unknown fields and extra YAML
// documents. A nil or empty raw leaves v as it is. The error never repeats a
// value from raw, which may be a secret written in by mistake.
func Decode(raw []byte, v any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return nil // only comments
		}
		return describe(err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("invalid options: expected a single YAML document")
	}
	return nil
}

var lineRe = regexp.MustCompile(`line (\d+)`)

// describe turns a decoder error into one without values. A type error
// quotes the rejected scalar, so only its line and kind are kept.
func describe(err error) error {
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return fmt.Errorf("invalid options: %w", err)
	}
	msgs := make([]string, 0, len(te.Errors))
	for _, m := range te.Errors {
		kind := "has the wrong type"
		if strings.Contains(m, "not found in type") {
			kind = "is not a known option"
		}
		at := "an entry"
		if g := lineRe.FindStringSubmatch(m); g != nil {
			at = "line " + g[1]
		}
		msgs = append(msgs, at+" "+kind)
	}
	return fmt.Errorf("invalid options: %s", strings.Join(msgs, "; "))
}

// Budget checks a read budget option. Zero means "use the default".
func Budget(d time.Duration) error {
	if d < 0 {
		return errors.New("budget must not be negative")
	}
	return nil
}
