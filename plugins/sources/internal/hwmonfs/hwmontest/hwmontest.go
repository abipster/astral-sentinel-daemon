// Package hwmontest builds a fake sysfs tree for tests: hwmon devices and PCI
// devices in a temporary directory.
package hwmontest

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

// Tree is a fake sysfs tree. Its numbers are only for tests; code under test
// finds devices by name.
type Tree struct {
	t *testing.T
	// HwmonRoot stands for /sys/class/hwmon.
	HwmonRoot string
	// PCIRoot stands for /sys/bus/pci/devices.
	PCIRoot string
}

// New creates an empty tree in t.TempDir().
func New(t *testing.T) *Tree {
	t.Helper()
	base := t.TempDir()
	tr := &Tree{t: t, HwmonRoot: filepath.Join(base, "hwmon"), PCIRoot: filepath.Join(base, "pci")}
	for _, d := range []string{tr.HwmonRoot, tr.PCIRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return tr
}

func (tr *Tree) dir(n int) string { return filepath.Join(tr.HwmonRoot, "hwmon"+strconv.Itoa(n)) }

func (tr *Tree) must(err error) {
	tr.t.Helper()
	if err != nil {
		tr.t.Fatal(err)
	}
}

// AddDevice creates hwmon<n> with the given name and returns its directory.
func (tr *Tree) AddDevice(n int, name string) string {
	tr.t.Helper()
	d := tr.dir(n)
	tr.must(os.MkdirAll(d, 0o755))
	tr.SetAttr(n, "name", name+"\n")
	return d
}

// SetAttr writes (or replaces) an attribute file of hwmon<n>.
func (tr *Tree) SetAttr(n int, file, content string) {
	tr.t.Helper()
	p := filepath.Join(tr.dir(n), file)
	tr.must(os.RemoveAll(p))
	tr.must(os.WriteFile(p, []byte(content), 0o644))
}

// RemoveAttr deletes an attribute file of hwmon<n>.
func (tr *Tree) RemoveAttr(n int, file string) {
	tr.t.Helper()
	tr.must(os.Remove(filepath.Join(tr.dir(n), file)))
}

// RemoveDevice deletes hwmon<n>, as when a device unbinds.
func (tr *Tree) RemoveDevice(n int) {
	tr.t.Helper()
	tr.must(os.RemoveAll(tr.dir(n)))
}

// MakeUnreadable turns an attribute into a directory, so reading it fails
// even when the tests run as root.
func (tr *Tree) MakeUnreadable(n int, file string) {
	tr.t.Helper()
	p := filepath.Join(tr.dir(n), file)
	tr.must(os.RemoveAll(p))
	tr.must(os.Mkdir(p, 0o755))
}

// BlockAttr turns an attribute into a FIFO with no writer, so reading it
// blocks. The test cleanup releases the reader.
func (tr *Tree) BlockAttr(n int, file string) {
	tr.t.Helper()
	p := filepath.Join(tr.dir(n), file)
	tr.must(os.RemoveAll(p))
	tr.must(syscall.Mkfifo(p, 0o644))
	tr.t.Cleanup(func() {
		// Opening read-write never blocks and wakes a reader stuck in open.
		if f, err := os.OpenFile(p, os.O_RDWR, 0); err == nil {
			_ = f.Close()
		}
	})
}

// AddPCIDevice creates a PCI device directory. A non-empty driver adds a
// "driver" symlink whose target ends in that name.
func (tr *Tree) AddPCIDevice(addr, driver string) {
	tr.t.Helper()
	tr.must(os.MkdirAll(filepath.Join(tr.PCIRoot, addr), 0o755))
	tr.SetPCIDriver(addr, driver)
}

// SetPCIDriver rebinds the device to driver; an empty driver unbinds it.
func (tr *Tree) SetPCIDriver(addr, driver string) {
	tr.t.Helper()
	link := filepath.Join(tr.PCIRoot, addr, "driver")
	tr.must(os.RemoveAll(link))
	if driver != "" {
		tr.must(os.Symlink(filepath.Join("..", "..", "..", "bus", "pci", "drivers", driver), link))
	}
}

// RemovePCIDevice deletes the PCI device directory.
func (tr *Tree) RemovePCIDevice(addr string) {
	tr.t.Helper()
	tr.must(os.RemoveAll(filepath.Join(tr.PCIRoot, addr)))
}
