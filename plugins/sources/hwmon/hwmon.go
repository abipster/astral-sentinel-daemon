// Package hwmon is a generic, read-only source for Linux hwmon devices, such
// as the corsair-psu driver. It finds the device by its name, never by its
// hwmon<N> number, and exposes only the attributes the config maps.
package hwmon

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
	"github.com/abipster/astral-sentinel-daemon/plugins/sources/internal/bounded"
	"github.com/abipster/astral-sentinel-daemon/plugins/sources/internal/hwmonfs"
	"github.com/abipster/astral-sentinel-daemon/plugins/sources/internal/options"
)

// Name is the registered name of the source.
const Name = "hwmon"

func init() { plugin.RegisterSource(Name, New) }

// attribute maps one hwmon file to a metric.
type attribute struct {
	File   string   `yaml:"file"`
	Metric string   `yaml:"metric"`
	Scale  *float64 `yaml:"scale"`
}

// config holds the YAML options of the source.
type config struct {
	Root       string        `yaml:"root"`
	Name       string        `yaml:"name"`
	Budget     time.Duration `yaml:"budget"`
	Attributes []attribute   `yaml:"attributes"`
}

// mapping is a validated attribute: the scale is always set.
type mapping struct {
	file, metric string
	scale        float64
}

// Source reads the mapped attributes of one hwmon device.
type Source struct {
	root     string
	devName  string
	mappings []mapping
	reader   *bounded.Reader
	dir      string // cached device directory; only used by the reader goroutine
}

// New builds the source from its YAML options.
func New(cfg plugin.SourceConfig) (plugin.Source, error) {
	var c config
	if err := options.Decode(cfg.Raw, &c); err != nil {
		return nil, fmt.Errorf("source %s: %w", Name, err)
	}
	maps, err := validate(c)
	if err != nil {
		return nil, fmt.Errorf("source %s: %w", Name, err)
	}
	root := c.Root
	if root == "" {
		root = hwmonfs.DefaultRoot
	}
	return &Source{root: root, devName: c.Name, mappings: maps, reader: bounded.New(c.Budget)}, nil
}

func validate(c config) ([]mapping, error) {
	if c.Name == "" {
		return nil, errors.New("option name is required")
	}
	if err := options.Budget(c.Budget); err != nil {
		return nil, err
	}
	if len(c.Attributes) == 0 {
		return nil, errors.New("option attributes needs at least one entry")
	}
	seen := map[string]bool{}
	maps := make([]mapping, 0, len(c.Attributes))
	for i, a := range c.Attributes {
		m, err := newMapping(a)
		if err != nil {
			return nil, fmt.Errorf("attributes[%d]: %w", i, err)
		}
		if seen[m.metric] {
			return nil, fmt.Errorf("attributes[%d]: metric %q is mapped twice", i, m.metric)
		}
		seen[m.metric] = true
		maps = append(maps, m)
	}
	return maps, nil
}

func newMapping(a attribute) (mapping, error) {
	if a.File == "" || a.File != filepath.Base(a.File) || a.File == "." || a.File == ".." {
		return mapping{}, errors.New("file must be a plain attribute file name")
	}
	if a.Metric == "" {
		return mapping{}, errors.New("metric is required")
	}
	scale := defaultScale(a.File)
	if a.Scale != nil {
		scale = *a.Scale
		if scale == 0 || math.IsNaN(scale) || math.IsInf(scale, 0) {
			return mapping{}, errors.New("scale must be a finite, non-zero number")
		}
	}
	return mapping{file: a.File, metric: a.Metric, scale: scale}, nil
}

// defaultScale converts the raw hwmon unit to SI by the attribute prefix:
// in, curr and temp are in milli-units, power is in micro-watts. Only
// readings and thresholds are converted; other attributes keep scale 1.
func defaultScale(file string) float64 {
	if !isMeasurement(file) {
		return 1 // status flags such as temp1_alarm are not measurements
	}
	switch {
	case strings.HasPrefix(file, "in"), strings.HasPrefix(file, "curr"), strings.HasPrefix(file, "temp"):
		return 0.001
	case strings.HasPrefix(file, "power"):
		return 1e-6
	}
	return 1
}

// measurementSuffixes are the attribute kinds that hold a reading or a
// threshold, which the default scale applies to.
var measurementSuffixes = []string{
	"_input", "_average", "_highest", "_lowest", "_min", "_max", "_crit", "_lcrit",
	"_emergency", "_cap", "_rated_min", "_rated_max",
	"_min_hyst", "_max_hyst", "_crit_hyst", "_lcrit_hyst", "_emergency_hyst",
}

func isMeasurement(file string) bool {
	for _, s := range measurementSuffixes {
		if strings.HasSuffix(file, s) {
			return true
		}
	}
	return false
}

// Name returns "hwmon".
func (s *Source) Name() string { return Name }

// Read returns the mapped attributes in SI units. A missing or unreadable
// attribute fails the whole read; no partial sample is returned.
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

// read runs on the reader goroutine. On a read error it rediscovers the
// device once, since it may have returned under another number.
func (s *Source) read() (plugin.Sample, error) {
	if !s.cachedDirIsOurs() {
		if err := s.discover(); err != nil {
			return plugin.Sample{}, err
		}
	}
	values, err := s.readAll()
	if err == nil {
		return s.sample(values), nil
	}
	if derr := s.discover(); derr != nil {
		return plugin.Sample{}, derr
	}
	if values, err = s.readAll(); err != nil {
		return plugin.Sample{}, err
	}
	return s.sample(values), nil
}

func (s *Source) sample(values map[string]float64) plugin.Sample {
	return plugin.Sample{At: time.Now(), Values: values}
}

// cachedDirIsOurs reports whether the cached directory still holds the
// device: the number may have been reused by an unrelated device.
func (s *Source) cachedDirIsOurs() bool {
	if s.dir == "" {
		return false
	}
	b, err := os.ReadFile(filepath.Join(s.dir, "name"))
	return err == nil && strings.TrimSpace(string(b)) == s.devName
}

func (s *Source) discover() error {
	dir, err := hwmonfs.Discover(s.root, s.devName)
	if err != nil {
		s.dir = ""
		return hwmonfs.Redact(err, s.devName)
	}
	s.dir = dir
	return nil
}

func (s *Source) readAll() (map[string]float64, error) {
	values := make(map[string]float64, len(s.mappings))
	for _, m := range s.mappings {
		b, err := os.ReadFile(filepath.Join(s.dir, m.file))
		if err != nil {
			return nil, fmt.Errorf("read attribute %q: %w", m.file, plugin.ErrReadFailed)
		}
		raw, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
		if err != nil || math.IsNaN(raw) || math.IsInf(raw, 0) {
			return nil, fmt.Errorf("attribute %q is not a number: %w", m.file, plugin.ErrReadFailed)
		}
		v := raw * m.scale
		if math.IsInf(v, 0) {
			return nil, fmt.Errorf("attribute %q overflows after scaling: %w", m.file, plugin.ErrReadFailed)
		}
		values[m.metric] = v
	}
	return values, nil
}
