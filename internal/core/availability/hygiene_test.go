package availability

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// productionFiles parses the non-test files of the package.
func productionFiles(t *testing.T) map[string]*ast.File {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, p, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		files[p] = f
	}
	if len(files) == 0 {
		t.Fatal("no production files")
	}
	return files
}

// TestPureImports checks the package imports only pkg/plugin and a small set
// of standard packages: no os, config, policy or plugin package.
func TestPureImports(t *testing.T) {
	allowed := map[string]bool{
		"errors": true, "fmt": true, "sort": true, "time": true,
		"github.com/abipster/astral-sentinel-daemon/pkg/plugin": true,
	}
	for name, f := range productionFiles(t) {
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if !allowed[path] {
				t.Errorf("%s imports %s", name, path)
			}
		}
	}
}

// TestNoClocksGoroutinesOrTimers checks the package never reads the clock,
// sleeps, starts a goroutine or makes a timer.
func TestNoClocksGoroutinesOrTimers(t *testing.T) {
	banned := map[string]bool{
		"Now": true, "Since": true, "Until": true, "Sleep": true, "After": true,
		"AfterFunc": true, "Tick": true, "NewTimer": true, "NewTicker": true,
	}
	for name, f := range productionFiles(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.GoStmt:
				t.Errorf("%s: go statement", name)
			case *ast.SelectorExpr:
				if id, ok := n.X.(*ast.Ident); ok && id.Name == "time" && banned[n.Sel.Name] {
					t.Errorf("%s: time.%s", name, n.Sel.Name)
				}
			}
			return true
		})
	}
}

// TestOutputHasNoPowerFields covers Rule 2: nothing in Output, Status or an
// event names a level, an action, a countdown or a power-off.
func TestOutputHasNoPowerFields(t *testing.T) {
	banned := regexp.MustCompile(`(?i)level|action|countdown|power|shutdown|off`)
	types := []any{
		Output{}, Status{}, SourceStatus{}, ModeChanged{}, SourceStateChanged{},
		SourceDegraded{}, SourceRestored{}, ModeStuck{},
	}
	for _, v := range types {
		rt := reflect.TypeOf(v)
		for i := 0; i < rt.NumField(); i++ {
			if banned.MatchString(rt.Field(i).Name) {
				t.Errorf("%s.%s", rt.Name(), rt.Field(i).Name)
			}
		}
	}
}

// TestNoSetupSpecificValues covers Rule 9: no PCI address, serial-like token
// or kernel version in the package.
func TestNoSetupSpecificValues(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	bad := []*regexp.Regexp{
		regexp.MustCompile(`\b[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]\b`),
		regexp.MustCompile(`\b\d+\.\d+\.\d+-\d+-[a-z]+`),
		regexp.MustCompile(`(?i)serial\s*[:=]\s*"`),
	}
	for _, p := range paths {
		b, err := readFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, re := range bad {
			if m := re.Find(b); m != nil {
				t.Errorf("%s: %q", p, m)
			}
		}
	}
}

func readFile(path string) ([]byte, error) { return os.ReadFile(path) }
