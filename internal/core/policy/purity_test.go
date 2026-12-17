package policy

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/abipster/astral-sentinel-daemon/internal/core/config"
)

// parsePackage parses the package's non-test files.
func parsePackage(t *testing.T) (*token.FileSet, []*ast.File) {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, p, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		t.Fatal("no source files found")
	}
	return fset, files
}

// The engine is pure: it imports only these packages, never reads the clock,
// and starts no goroutines or timers.
func TestPurity_NoIOClockOrGoroutines(t *testing.T) {
	allowed := map[string]bool{
		"errors": true, "fmt": true, "math": true, "slices": true, "time": true,
		"github.com/abipster/astral-sentinel-daemon/internal/core/config": true,
		"github.com/abipster/astral-sentinel-daemon/pkg/plugin":           true,
	}
	forbidden := map[string]bool{
		"Now": true, "Since": true, "Until": true, "Sleep": true, "After": true,
		"AfterFunc": true, "NewTimer": true, "NewTicker": true, "Tick": true,
	}
	fset, files := parsePackage(t)
	for _, f := range files {
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); !allowed[p] {
				t.Errorf("%s imports %q", fset.Position(imp.Pos()), p)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.GoStmt:
				t.Errorf("%s starts a goroutine", fset.Position(x.Pos()))
			case *ast.SelectorExpr:
				if id, ok := x.X.(*ast.Ident); ok && id.Name == "time" && forbidden[x.Sel.Name] {
					t.Errorf("%s calls time.%s", fset.Position(x.Pos()), x.Sel.Name)
				}
			}
			return true
		})
	}
}

// Scenario: Thresholds come from config (Rule 6): no threshold of the preset
// is written as a number in the engine's code.
func TestThresholds_NoPresetLiteralInCode(t *testing.T) {
	cfg, err := config.LoadPreset()
	if err != nil {
		t.Fatal(err)
	}
	thresholds := map[float64]bool{cfg.Settings.Recovery.Below: true}
	for _, r := range cfg.Rules {
		thresholds[r.Above] = true
		for _, c := range r.And {
			thresholds[c.Above] = true
		}
	}
	fset, files := parsePackage(t)
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || (lit.Kind != token.INT && lit.Kind != token.FLOAT) {
				return true
			}
			if v, err := strconv.ParseFloat(lit.Value, 64); err == nil && thresholds[v] {
				t.Errorf("%s: preset threshold %s written in code", fset.Position(lit.Pos()), lit.Value)
			}
			return true
		})
	}
}
