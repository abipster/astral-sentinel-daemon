// Package hwmonfs finds hwmon devices by name. The number in hwmon<N> changes
// between boots, so nothing here or in a config may depend on it.
package hwmonfs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// DefaultRoot is where the kernel lists hwmon devices.
const DefaultRoot = "/sys/class/hwmon"

// ErrAmbiguous is wrapped by the error Discover returns when two devices have
// the same name. That error names both paths, so a source that passes it to
// callers must drop the paths first (see Redact).
var ErrAmbiguous = errors.New("hwmon device name is not unique")

// Redact returns err without host paths: an ambiguous-name error becomes a
// plain one, and any other error is returned as it is.
func Redact(err error, name string) error {
	if errors.Is(err, ErrAmbiguous) {
		return fmt.Errorf("more than one hwmon device named %q: %w", name, plugin.ErrReadFailed)
	}
	return err
}

// Discover returns the directory under root whose "name" file, trimmed,
// equals name. No match is plugin.ErrDeviceGone. Two matches are an error
// that names both paths.
func Discover(root, name string) (string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("hwmon root is missing: %w", plugin.ErrDeviceGone)
		}
		return "", fmt.Errorf("list hwmon root: %w", plugin.ErrReadFailed)
	}
	var found []string
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		b, err := os.ReadFile(filepath.Join(dir, "name"))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				continue // not a device, or it vanished while listing
			}
			return "", fmt.Errorf("read hwmon device name: %w", plugin.ErrReadFailed)
		}
		if strings.TrimSpace(string(b)) == name {
			found = append(found, dir)
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("no hwmon device named %q: %w", name, plugin.ErrDeviceGone)
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("more than one hwmon device named %q: %s and %s: %w: %w",
			name, found[0], found[1], ErrAmbiguous, plugin.ErrReadFailed)
	}
}
