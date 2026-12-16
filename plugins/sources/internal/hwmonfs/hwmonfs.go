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

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
)

// DefaultRoot is where the kernel lists hwmon devices.
const DefaultRoot = "/sys/class/hwmon"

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
			continue // not a device, or it vanished while listing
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
		return "", fmt.Errorf("more than one hwmon device named %q: %s and %s: %w",
			name, found[0], found[1], plugin.ErrReadFailed)
	}
}
