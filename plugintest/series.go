package plugintest

import (
	"encoding/json"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
	"github.com/jefflaplante/aegis-plugin-sdk/series"
)

// CheckSeries checks the plugin's `metrics` and `series` tools against the
// convention (package series): both are shared, every metric has an id, a
// label and a unit, and each gives points that are dates of the range, in
// order, by day and by week. It calls as the owner's command line, whom
// nothing is withheld from. The results by day come back for the caller's
// own checks.
func CheckSeries(t testing.TB, p *plugin.Plugin) map[string]series.Series {
	t.Helper()
	m := p.Manifest()
	for _, name := range []string{"metrics", "series"} {
		found := false
		for _, tool := range m.Tools {
			if tool.Name == name {
				found = true
				if !tool.Share || tool.Effect != protocol.EffectRead {
					t.Errorf("%s: not a shared read tool", name)
				}
			}
		}
		if !found {
			t.Fatalf("plugin %s has no %s tool", p.Name, name)
		}
	}
	call := func(tool string, args, into any) {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		res, err := p.Call(tool, raw, protocol.CallContext{Origin: protocol.OriginCLI, Principal: protocol.PrincipalOwner})
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if !res.OK {
			t.Fatalf("%s: %s", tool, res.Error)
		}
		raw, err = json.Marshal(res.Data)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
	}
	var list struct {
		Metrics []series.Metric `json:"metrics"`
	}
	call("metrics", map[string]any{}, &list)
	if len(list.Metrics) == 0 {
		t.Fatalf("plugin %s lists no metrics", p.Name)
	}
	out := map[string]series.Series{}
	seen := map[string]bool{}
	for _, metric := range list.Metrics {
		if metric.ID == "" || metric.Label == "" || metric.Unit == "" || seen[metric.ID] {
			t.Errorf("metric %+v: needs an id of its own, a label and a unit", metric)
			continue
		}
		seen[metric.ID] = true
		for _, grain := range []string{series.Day, series.Week} {
			var res series.Result
			call("series", map[string]any{"metrics": []string{metric.ID}, "days": 120, "grain": grain}, &res)
			if err := res.Check(); err != nil {
				t.Errorf("series by %s: %v", grain, err)
			}
			if s, ok := res.Get(metric.ID); !ok {
				t.Errorf("series by %s: no %s", grain, metric.ID)
			} else if grain == series.Day {
				out[metric.ID] = s
			}
		}
	}
	return out
}
