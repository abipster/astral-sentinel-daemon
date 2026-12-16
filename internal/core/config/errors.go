package config

import (
	"fmt"
	"strings"
)

// ValidationError is one problem in a config, at a field path such as
// "rules[1].above".
type ValidationError struct {
	// Path is the field path. It is empty for a problem with the whole file.
	Path string
	// Message says what is wrong. It never holds a secret value.
	Message string
	// Line is the line in the file, when known, or 0.
	Line int
}

func (e *ValidationError) Error() string {
	var b strings.Builder
	if e.Path != "" {
		b.WriteString(e.Path)
		b.WriteString(": ")
	}
	b.WriteString(e.Message)
	if e.Line > 0 {
		fmt.Fprintf(&b, " (line %d)", e.Line)
	}
	return b.String()
}

// Errors is every problem found in a config, in file order.
type Errors []*ValidationError

func (es Errors) Error() string {
	lines := make([]string, len(es))
	for i, e := range es {
		lines[i] = e.Error()
	}
	return strings.Join(lines, "\n")
}

// errs collects validation errors.
type errs struct{ list Errors }

func (c *errs) add(path string, line int, format string, args ...any) {
	c.list = append(c.list, &ValidationError{Path: path, Message: fmt.Sprintf(format, args...), Line: line})
}

// err returns the collected errors, or nil when there are none.
func (c *errs) err() error {
	if len(c.list) == 0 {
		return nil
	}
	return c.list
}

// field joins a parent path and a key.
func field(parent, key string) string {
	if parent == "" {
		return key
	}
	return parent + "." + key
}

// index joins a parent path and a list index.
func index(parent string, i int) string {
	return fmt.Sprintf("%s[%d]", parent, i)
}

// parent returns the path one step up: "rules" for "rules[1]" and "rules[1]"
// for "rules[1].above".
func parent(path string) string {
	if i := strings.LastIndexAny(path, ".["); i >= 0 {
		return path[:i]
	}
	return ""
}
