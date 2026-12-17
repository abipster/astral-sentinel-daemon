package hwmonfs_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abipster/astral-sentinel-daemon/pkg/plugin"
	"github.com/abipster/astral-sentinel-daemon/plugins/sources/internal/hwmonfs"
	"github.com/abipster/astral-sentinel-daemon/plugins/sources/internal/hwmonfs/hwmontest"
)

func TestHwmonfs_DiscoveryByName(t *testing.T) {
	tr := hwmontest.New(t)
	tr.AddDevice(0, "other")
	want := tr.AddDevice(3, "fakepsu")
	got, err := hwmonfs.Discover(tr.HwmonRoot, "fakepsu")
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}

	// The same device returns under another number, among other devices.
	tr.RemoveDevice(3)
	tr.AddDevice(5, "another")
	want = tr.AddDevice(7, "fakepsu")
	got, err = hwmonfs.Discover(tr.HwmonRoot, "fakepsu")
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestHwmonfs_NoMatch(t *testing.T) {
	tr := hwmontest.New(t)
	tr.AddDevice(0, "other")
	if err := os.WriteFile(filepath.Join(tr.HwmonRoot, "stray-file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := hwmonfs.Discover(tr.HwmonRoot, "fakepsu"); !errors.Is(err, plugin.ErrDeviceGone) {
		t.Fatalf("got %v", err)
	}
}

func TestHwmonfs_RootMissingOrBad(t *testing.T) {
	tr := hwmontest.New(t)
	if _, err := hwmonfs.Discover(filepath.Join(tr.HwmonRoot, "absent"), "x"); !errors.Is(err, plugin.ErrDeviceGone) {
		t.Fatalf("missing root: %v", err)
	}
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := hwmonfs.Discover(file, "x"); !errors.Is(err, plugin.ErrReadFailed) {
		t.Fatalf("root is a file: %v", err)
	}
}

func TestHwmonfs_TwoDevicesSameName(t *testing.T) {
	tr := hwmontest.New(t)
	a := tr.AddDevice(1, "fakepsu")
	b := tr.AddDevice(2, "fakepsu")
	_, err := hwmonfs.Discover(tr.HwmonRoot, "fakepsu")
	if err == nil || !strings.Contains(err.Error(), a) || !strings.Contains(err.Error(), b) {
		t.Fatalf("error should name both paths %q and %q: %v", a, b, err)
	}
	if errors.Is(err, plugin.ErrDeviceGone) {
		t.Error("two devices must not look like a missing device")
	}
}

func TestHwmonfs_NameReadError(t *testing.T) {
	tr := hwmontest.New(t)
	tr.AddDevice(0, "fakepsu")
	tr.MakeUnreadable(0, "name") // a directory: reading fails with EISDIR
	if _, err := hwmonfs.Discover(tr.HwmonRoot, "fakepsu"); !errors.Is(err, plugin.ErrReadFailed) || errors.Is(err, plugin.ErrDeviceGone) {
		t.Fatalf("got %v", err)
	}
}

func TestHwmonfs_RedactDropsPaths(t *testing.T) {
	tr := hwmontest.New(t)
	a := tr.AddDevice(1, "fakepsu")
	tr.AddDevice(2, "fakepsu")
	_, err := hwmonfs.Discover(tr.HwmonRoot, "fakepsu")
	if !errors.Is(err, hwmonfs.ErrAmbiguous) {
		t.Fatalf("got %v", err)
	}
	red := hwmonfs.Redact(err, "fakepsu")
	if strings.Contains(red.Error(), a) || strings.Contains(red.Error(), tr.HwmonRoot) || !errors.Is(red, plugin.ErrReadFailed) {
		t.Errorf("redacted error %q", red)
	}
	other := errors.New("other")
	if hwmonfs.Redact(other, "x") != other {
		t.Error("other errors must pass through")
	}
}
