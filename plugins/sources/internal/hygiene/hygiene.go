// Package hygiene holds tests that scan the source packages for what must
// never be in them: writes to sysfs (the sources are read-only) and values
// that belong to one setup (Rule 9).
package hygiene
