// Package pcidriver is a read-only source that reports which driver is bound
// to a PCI device, as gpu.driver.nvidia and gpu.driver.vfio_pci (0 or 1).
package pcidriver

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
	"github.com/abipster/astral-sentinel-daemon/plugins/sources/internal/bounded"
	"github.com/abipster/astral-sentinel-daemon/plugins/sources/internal/options"
)

// Name is the registered name of the source.
const Name = "pcidriver"

// DefaultRoot is where the kernel lists PCI devices.
const DefaultRoot = "/sys/bus/pci/devices"

func init() { plugin.RegisterSource(Name, New) }

// config holds the YAML options of the source. Device has no default: the
// PCI address belongs to the setup (Rule 9).
type config struct {
	Device string        `yaml:"device"`
	Root   string        `yaml:"root"`
	Budget time.Duration `yaml:"budget"`
}

// Source reads the driver bound to one PCI device.
type Source struct {
	root   string
	device string
	reader *bounded.Reader
}

// New builds the source from its YAML options.
func New(cfg plugin.SourceConfig) (plugin.Source, error) {
	var c config
	if err := options.Decode(cfg.Raw, &c); err != nil {
		return nil, fmt.Errorf("source %s: %w", Name, err)
	}
	if c.Device == "" {
		return nil, fmt.Errorf("source %s: option device is required", Name)
	}
	if c.Device != filepath.Base(c.Device) || c.Device == "." || c.Device == ".." {
		return nil, fmt.Errorf("source %s: option device must be a PCI address", Name)
	}
	if err := options.Budget(c.Budget); err != nil {
		return nil, fmt.Errorf("source %s: %w", Name, err)
	}
	root := c.Root
	if root == "" {
		root = DefaultRoot
	}
	return &Source{root: root, device: c.Device, reader: bounded.New(c.Budget)}, nil
}

// Name returns "pcidriver".
func (s *Source) Name() string { return Name }

// Read returns 1 for the bound driver (nvidia or vfio-pci) and 0 for the
// other metric. Any other driver, or none, gives 0 for both.
func (s *Source) Read(ctx context.Context) (plugin.Sample, error) {
	sample, err := s.reader.Do(ctx, s.read)
	if err != nil {
		return plugin.Sample{}, fmt.Errorf("source %s: %w", Name, err)
	}
	return sample, nil
}

// Close stops the reader.
func (s *Source) Close() error {
	s.reader.Close()
	return nil
}

func (s *Source) read() (plugin.Sample, error) {
	devDir := filepath.Join(s.root, s.device)
	if _, err := os.Stat(devDir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return plugin.Sample{}, fmt.Errorf("PCI device is not present: %w", plugin.ErrDeviceGone)
		}
		return plugin.Sample{}, fmt.Errorf("stat PCI device: %w", plugin.ErrReadFailed)
	}
	driver, err := boundDriver(devDir)
	if err != nil {
		return plugin.Sample{}, err
	}
	if driver == "" {
		// No link: unbound, or the device vanished since the stat above.
		if _, err := os.Stat(devDir); errors.Is(err, fs.ErrNotExist) {
			return plugin.Sample{}, fmt.Errorf("PCI device is not present: %w", plugin.ErrDeviceGone)
		}
	}
	values := map[string]float64{plugin.MetricGPUDriverNVIDIA: 0, plugin.MetricGPUDriverVFIOPCI: 0}
	switch driver {
	case "nvidia":
		values[plugin.MetricGPUDriverNVIDIA] = 1
	case "vfio-pci":
		values[plugin.MetricGPUDriverVFIOPCI] = 1
	}
	return plugin.Sample{At: time.Now(), Values: values}, nil
}

// boundDriver returns the base name of the driver link, or "" when the
// device has no driver.
func boundDriver(devDir string) (string, error) {
	target, err := os.Readlink(filepath.Join(devDir, "driver"))
	if err != nil {
		// No link, or a "driver" that is not a symlink: no driver bound.
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EINVAL) {
			return "", nil
		}
		return "", fmt.Errorf("read driver link: %w", plugin.ErrReadFailed)
	}
	return filepath.Base(target), nil
}
