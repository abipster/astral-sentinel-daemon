package loop_test

import (
	"go/build/constraint"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCoreHasNoOSSpecificFiles covers Rule 8 for the loop and the code it
// depends on: no production file under internal/core is built for some
// platforms only, by a build constraint or a GOOS file name. OS-specific
// code such as sd_notify lives outside core and is injected.
func TestCoreHasNoOSSpecificFiles(t *testing.T) {
	osSuffix := []string{"_unix", "_linux", "_darwin", "_windows", "_other", "_bsd"}
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		base := strings.TrimSuffix(filepath.Base(path), ".go")
		for _, s := range osSuffix {
			if strings.HasSuffix(base, s) {
				t.Errorf("%s: OS-specific file name", path)
			}
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(b), "\n") {
			if constraint.IsGoBuild(line) || constraint.IsPlusBuild(line) {
				t.Errorf("%s: build constraint %q", path, line)
			}
			if strings.HasPrefix(line, "package ") {
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
