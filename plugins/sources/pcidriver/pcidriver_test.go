package pcidriver_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
	"github.com/abipster/astral-sentinel-daemon/plugins/sources/internal/hwmonfs/hwmontest"
	_ "github.com/abipster/astral-sentinel-daemon/plugins/sources/pcidriver"
)

// fakeAddr is an obviously fake PCI address, used only in these tests.
const fakeAddr = "0000:00:00.0"

func newSource(t *testing.T, raw string) plugin.Source {
	t.Helper()
	f, ok := plugin.LookupSource("pcidriver")
	if !ok {
		t.Fatal("pcidriver is not registered")
	}
	src, err := f(plugin.SourceConfig{Name: "pcidriver", Raw: []byte(raw)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = src.Close() })
	return src
}

func opts(tr *hwmontest.Tree) string {
	return "device: " + fakeAddr + "\nroot: " + tr.PCIRoot + "\n"
}

func TestPCIDriver_BoundDriver(t *testing.T) {
	tests := []struct {
		driver       string
		nvidia, vfio float64
	}{
		{"nvidia", 1, 0},
		{"vfio-pci", 0, 1},
		{"", 0, 0},
		{"nouveau", 0, 0},
	}
	for _, tt := range tests {
		t.Run("driver="+tt.driver, func(t *testing.T) {
			tr := hwmontest.New(t)
			tr.AddPCIDevice(fakeAddr, tt.driver)
			src := newSource(t, opts(tr))
			s, err := src.Read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if s.Values[plugin.MetricGPUDriverNVIDIA] != tt.nvidia || s.Values[plugin.MetricGPUDriverVFIOPCI] != tt.vfio || len(s.Values) != 2 {
				t.Errorf("values = %v", s.Values)
			}
			if s.At.IsZero() {
				t.Error("At not set")
			}
		})
	}
}

func TestPCIDriver_DriverFileNotALink(t *testing.T) {
	tr := hwmontest.New(t)
	tr.AddPCIDevice(fakeAddr, "")
	if err := os.WriteFile(filepath.Join(tr.PCIRoot, fakeAddr, "driver"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := newSource(t, opts(tr)).Read(context.Background())
	if err != nil || s.Values[plugin.MetricGPUDriverNVIDIA] != 0 || s.Values[plugin.MetricGPUDriverVFIOPCI] != 0 {
		t.Fatalf("got %v, %v", s, err)
	}
}

func TestPCIDriver_DeviceMissingAndLinkChanges(t *testing.T) {
	tr := hwmontest.New(t)
	src := newSource(t, opts(tr))
	if _, err := src.Read(context.Background()); !errors.Is(err, plugin.ErrDeviceGone) {
		t.Fatalf("absent device: %v", err)
	}
	tr.AddPCIDevice(fakeAddr, "nvidia")
	s, err := src.Read(context.Background())
	if err != nil || s.Values[plugin.MetricGPUDriverNVIDIA] != 1 {
		t.Fatalf("got %v, %v", s, err)
	}
	tr.SetPCIDriver(fakeAddr, "vfio-pci")
	s, err = src.Read(context.Background())
	if err != nil || s.Values[plugin.MetricGPUDriverVFIOPCI] != 1 || s.Values[plugin.MetricGPUDriverNVIDIA] != 0 {
		t.Fatalf("after rebind: %v, %v", s, err)
	}
	tr.RemovePCIDevice(fakeAddr)
	if _, err := src.Read(context.Background()); !errors.Is(err, plugin.ErrDeviceGone) {
		t.Fatalf("removed device: %v", err)
	}
}

func TestPCIDriver_Options(t *testing.T) {
	f, _ := plugin.LookupSource("pcidriver")
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"no options, no default device", "", "device is required"},
		{"empty device", "device: ''\n", "device is required"},
		{"unknown option", "device: x\nbogus: 1\n", "invalid options"},
		{"device with a path", "device: ../x\n", "PCI address"},
		{"negative budget", "device: x\nbudget: -1s\n", "budget"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var raw []byte
			if tt.raw != "" {
				raw = []byte(tt.raw)
			}
			_, err := f(plugin.SourceConfig{Name: "pcidriver", Raw: raw})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want %q", err, tt.want)
			}
		})
	}
	// The default root is used when none is given.
	src, err := f(plugin.SourceConfig{Name: "pcidriver", Raw: []byte("device: " + fakeAddr + "\n")})
	if err != nil {
		t.Fatal(err)
	}
	if src.Name() != "pcidriver" {
		t.Errorf("name = %q", src.Name())
	}
	_ = src.Close()
}

func TestPCIDriver_StatError(t *testing.T) {
	tr := hwmontest.New(t)
	// A path component that is a file makes stat fail with ENOTDIR.
	file := filepath.Join(tr.PCIRoot, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	src := newSource(t, "device: "+fakeAddr+"\nroot: "+file+"\n")
	if _, err := src.Read(context.Background()); !errors.Is(err, plugin.ErrReadFailed) {
		t.Fatalf("got %v", err)
	}
}

func TestPCIDriver_LinkReadError(t *testing.T) {
	tr := hwmontest.New(t)
	tr.AddPCIDevice(fakeAddr, "")
	// An unreadable device dir makes Readlink fail with EACCES (not as root).
	if os.Geteuid() == 0 {
		t.Skip("permissions are not enforced for root")
	}
	if err := os.Chmod(filepath.Join(tr.PCIRoot, fakeAddr), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(tr.PCIRoot, fakeAddr), 0o755) })
	src := newSource(t, opts(tr))
	if _, err := src.Read(context.Background()); !errors.Is(err, plugin.ErrReadFailed) {
		t.Fatalf("got %v", err)
	}
}
