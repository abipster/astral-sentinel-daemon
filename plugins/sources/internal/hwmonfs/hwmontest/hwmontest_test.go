package hwmontest_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/abipster/astral-sentinel-daemon/plugins/sources/internal/hwmonfs/hwmontest"
)

func TestHwmontest_Tree(t *testing.T) {
	tr := hwmontest.New(t)
	dir := tr.AddDevice(2, "fake")
	tr.SetAttr(2, "a", "1\n")
	if b, err := os.ReadFile(filepath.Join(dir, "a")); err != nil || string(b) != "1\n" {
		t.Fatalf("attr: %q %v", b, err)
	}
	tr.RemoveAttr(2, "a")
	if _, err := os.Stat(filepath.Join(dir, "a")); err == nil {
		t.Error("attr not removed")
	}
	tr.MakeUnreadable(2, "b")
	if _, err := os.ReadFile(filepath.Join(dir, "b")); err == nil {
		t.Error("unreadable attr was read")
	}
	tr.BlockAttr(2, "c")
	if st, err := os.Stat(filepath.Join(dir, "c")); err != nil || st.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("blocking attr is not a fifo: %v", err)
	}
	tr.RemoveDevice(2)
	if _, err := os.Stat(dir); err == nil {
		t.Error("device not removed")
	}
}

func TestHwmontest_PCI(t *testing.T) {
	tr := hwmontest.New(t)
	tr.AddPCIDevice("dev0", "nvidia")
	link := filepath.Join(tr.PCIRoot, "dev0", "driver")
	if got, err := os.Readlink(link); err != nil || filepath.Base(got) != "nvidia" {
		t.Fatalf("link %q %v", got, err)
	}
	tr.SetPCIDriver("dev0", "")
	if _, err := os.Lstat(link); err == nil {
		t.Error("driver link not removed")
	}
	tr.RemovePCIDevice("dev0")
	if _, err := os.Stat(filepath.Join(tr.PCIRoot, "dev0")); err == nil {
		t.Error("pci device not removed")
	}
}
