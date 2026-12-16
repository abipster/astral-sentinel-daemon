package hygiene_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// roots are the directories this ticket owns, relative to this package.
var roots = []string{"../..", "../../../../pkg/plugin"}

const fakeAddr = "0000:00:00.0"

type file struct {
	path string
	text string
	test bool // a _test.go file
	fake bool // part of the fake sysfs helper
}

func files(t *testing.T) []file {
	t.Helper()
	var out []file
	for _, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(p, ".go") {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			slash := filepath.ToSlash(p)
			out = append(out, file{
				path: slash,
				text: string(b),
				test: strings.HasSuffix(p, "_test.go"),
				fake: strings.Contains(slash, "/hwmontest/"),
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(out) == 0 {
		t.Fatal("no Go files found")
	}
	return out
}

func TestHygiene_SourcesAreReadOnly(t *testing.T) {
	writes := regexp.MustCompile(`\b(os\.(WriteFile|Create|CreateTemp|Remove|RemoveAll|Mkdir|MkdirAll|Rename|Symlink|Link|Chmod|Chown|Truncate|OpenFile)|syscall\.(Mkfifo|Write|Unlink|Open))\b`)
	for _, f := range files(t) {
		if f.test || f.fake || strings.HasSuffix(f.path, "hygiene.go") {
			continue
		}
		if m := writes.FindString(f.text); m != "" {
			t.Errorf("%s calls %s: sources are read-only", f.path, m)
		}
	}
}

func TestHygiene_NoSetupSpecificValues(t *testing.T) {
	pciAddr := regexp.MustCompile(`(?i)\b[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]\b`)
	hwmonNum := regexp.MustCompile(`hwmon[0-9]`)
	for _, f := range files(t) {
		for _, m := range pciAddr.FindAllString(f.text, -1) {
			if m != fakeAddr {
				t.Errorf("%s contains a PCI address %q", f.path, m)
			}
		}
		if !f.test && strings.Contains(f.text, fakeAddr) {
			t.Errorf("%s uses the test address outside tests", f.path)
		}
		if !f.test && !f.fake && hwmonNum.MatchString(f.text) {
			t.Errorf("%s uses an hwmon<digit> path as an identifier", f.path)
		}
	}
}
