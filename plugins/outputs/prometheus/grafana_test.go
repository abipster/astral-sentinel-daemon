package prometheus

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

const dashboardPath = "grafana/astral-sentinel.json"

var (
	metricRe = regexp.MustCompile(`astral_[a-z0-9_]+`)
	// addrRe matches an IPv4 address, a host:port or a localhost name.
	addrRe = regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}\b|localhost|:\d{4,5}\b`)
)

// exprs returns every PromQL expression in the dashboard.
func exprs(t *testing.T, raw []byte) []string {
	t.Helper()
	var d struct {
		Panels []struct {
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("the dashboard does not parse: %v", err)
	}
	var out []string
	for _, p := range d.Panels {
		for _, tg := range p.Targets {
			out = append(out, tg.Expr)
		}
	}
	return out
}

// renderedNames returns the series names of a full snapshot, with the
// _sum and _count of the summary included.
func renderedNames(body string) map[string]bool {
	names := map[string]bool{}
	for _, l := range strings.Split(body, "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		names[l[:strings.IndexAny(l, "{ ")]] = true
	}
	return names
}

func TestGrafana_DashboardMatchesTheMetrics(t *testing.T) {
	raw, err := os.ReadFile(dashboardPath)
	if err != nil {
		t.Fatal(err)
	}
	o := newOutput(t, "")
	o.Observe(fullSnapshot())
	rendered := renderedNames(scrape(t, o))

	list := exprs(t, raw)
	if len(list) == 0 {
		t.Fatal("the dashboard has no expressions")
	}
	for _, e := range list {
		found := metricRe.FindAllString(e, -1)
		if len(found) == 0 {
			t.Errorf("expression %q names no astral_ series", e)
		}
		for _, name := range found {
			if !rendered[name] {
				t.Errorf("expression %q uses %s, which the plugin does not write", e, name)
			}
		}
	}
}

func TestGrafana_NoSetupSpecificValues(t *testing.T) {
	raw, err := os.ReadFile(dashboardPath)
	if err != nil {
		t.Fatal(err)
	}
	if m := addrRe.FindString(string(raw)); m != "" {
		t.Errorf("the dashboard holds an address or host name: %q", m)
	}
	var d struct {
		Templating struct {
			List []struct {
				Name string `json:"name"`
			} `json:"list"`
		} `json:"templating"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Templating.List) != 1 || d.Templating.List[0].Name != "DS_PROMETHEUS" {
		t.Errorf("want the DS_PROMETHEUS variable only, got %+v", d.Templating.List)
	}
	// Every datasource reference goes through the variable.
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if ds, ok := x["datasource"].(map[string]any); ok && ds["uid"] != "${DS_PROMETHEUS}" {
				t.Errorf("datasource uid %v is not the variable", ds["uid"])
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	var any1 any
	_ = json.Unmarshal(raw, &any1)
	walk(any1)
}
