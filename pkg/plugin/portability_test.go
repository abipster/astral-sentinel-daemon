package plugin_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

const modulePath = "github.com/abipster/astral-sentinel-daemon"

func goTool(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping the go tool checks in -short mode")
	}
	path, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go tool not found")
	}
	return path
}

func TestPortability_WindowsBuild(t *testing.T) {
	goBin := goTool(t)
	cmd := exec.Command(goBin, "build", "./pkg/plugin", "./internal/core/...")
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("GOOS=windows build failed: %v\n%s", err, out)
	}
}

func TestPortability_CoreImportsNoPlugins(t *testing.T) {
	goBin := goTool(t)
	cmd := exec.Command(goBin, "list", "-deps", "./internal/core/...")
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list failed: %v", err)
	}
	for _, pkg := range strings.Fields(string(out)) {
		if strings.HasPrefix(pkg, modulePath+"/plugins/") {
			t.Errorf("internal/core depends on %s", pkg)
		}
	}
}
