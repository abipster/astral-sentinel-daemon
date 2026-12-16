package config

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// Exit codes returned by Check.
const (
	CheckOK      = 0 // the file is valid
	CheckInvalid = 1 // the file could not be read or is not valid
)

// Check validates the config file at path without starting anything: it
// parses the file with Parse, then checks that every environment variable the
// file names is set and not empty. It prints "<path>: ok" to stdout, or one
// line per problem, each with its field path, to stderr. It returns CheckOK
// or CheckInvalid.
func Check(path string, lookup LookupFunc, stdout, stderr io.Writer) int {
	f, err := os.Open(path)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", err)
		return CheckInvalid
	}
	defer func() { _ = f.Close() }()

	cfg, err := Parse(f)
	if err == nil {
		err = CheckSecrets(cfg, lookup)
	}
	if err != nil {
		var list Errors
		if !errors.As(err, &list) {
			list = Errors{{Message: err.Error()}}
		}
		for _, e := range list {
			_, _ = fmt.Fprintf(stderr, "%s: %v\n", path, e)
		}
		return CheckInvalid
	}
	_, _ = fmt.Fprintf(stdout, "%s: ok\n", path)
	return CheckOK
}
