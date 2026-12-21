package series_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/plugintest"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
	"github.com/jefflaplante/aegis-plugin-sdk/series"
)

func steps() *plugin.Plugin {
	src := series.Source{
		Today: func() (string, error) { return "2026-03-11", nil }, // a Wednesday
		Metrics: func(*plugin.Call) ([]series.Metric, error) {
			return []series.Metric{
				{ID: "steps", Label: "Steps", Unit: "steps", Weekly: series.Sum},
				{ID: "weight", Label: "Weight", Unit: "kg", Category: "body"},
			}, nil
		},
		Points: func(_ *plugin.Call, m series.Metric, from, to string) ([]series.Point, error) {
			var out []series.Point
			for _, p := range []series.Point{{Date: "2026-03-01", Value: 1}, {Date: "2026-03-02", Value: 2}, {Date: "2026-03-08", Value: 4}, {Date: "2026-03-09", Value: 8}, {Date: "2026-03-11", Value: 16}} {
				if p.Date >= from && p.Date <= to {
					out = append(out, p)
				}
			}
			return out, nil
		},
		Withhold: func(c *plugin.Call, m series.Metric) (string, error) {
			if c.ForAgent() && m.Category == "body" {
				return "the owner keeps this from the agent", nil
			}
			return "", nil
		},
	}
	return &plugin.Plugin{Name: "walk", Version: "1", Description: "Steps.", Tools: src.Tools()}
}

func call(t *testing.T, p *plugin.Plugin, args string, cc protocol.CallContext) (*plugin.Result, series.Result) {
	t.Helper()
	res, err := p.Call("series", json.RawMessage(args), cc)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(res.Data)
	var out series.Result
	_ = json.Unmarshal(raw, &out)
	return res, out
}

func TestSeries(t *testing.T) {
	p := steps()
	got := plugintest.CheckSeries(t, p)
	if len(got["steps"].Points) != 5 {
		t.Fatalf("steps: %+v", got["steps"])
	}
	cli := protocol.CallContext{Origin: protocol.OriginCLI}
	_, week := call(t, p, `{"metrics":["steps","weight"],"from":"2026-03-01","grain":"week"}`, cli)
	s, _ := week.Get("steps")
	want := []series.Point{{Date: "2026-02-23", Value: 1}, {Date: "2026-03-02", Value: 6}, {Date: "2026-03-09", Value: 24}}
	if len(s.Points) != 3 || s.Points[0] != want[0] || s.Points[1] != want[1] || s.Points[2] != want[2] {
		t.Errorf("weeks of a sum: %+v, want %+v", s.Points, want)
	}
	if w, _ := week.Get("weight"); w.Points[2].Value != 12 {
		t.Errorf("weeks of a mean: %+v", w.Points)
	}
	if err := week.Check(); err != nil {
		t.Error(err)
	}
}

func TestSeriesRefuses(t *testing.T) {
	p := steps()
	cli := protocol.CallContext{Origin: protocol.OriginCLI}
	for args, want := range map[string]string{
		`{}`:                                        "name 1 to",
		`{"metrics":["nope"]}`:                      "no metric",
		`{"metrics":["steps","steps"]}`:             "named twice",
		`{"metrics":["steps"],"grain":"month"}`:     "day or week",
		`{"metrics":["steps"],"from":"2025-01-01"}`: "at most 400",
		`{"metrics":["steps"],"days":401}`:          "1 to 400",
		`{"metrics":["steps"],"from":"2026-03-12"}`: "after to",
		`{"metrics":["steps"],"from":"yesterday"}`:  "YYYY-MM-DD",
		`{"metrics":["steps"],"from":"2026-03-01","to":"2026-03-02","days":2}`: "not both",
	} {
		res, _ := call(t, p, args, cli)
		if res.OK || !strings.Contains(res.Error, want) {
			t.Errorf("%s: got %+v, want %q", args, res, want)
		}
	}
	if _, r := call(t, p, `{"metrics":["steps"],"from":"2025-02-05"}`, cli); r.From != "2025-02-05" {
		t.Errorf("400 days exactly should pass: %+v", r)
	}
}

func TestSeriesWithheld(t *testing.T) {
	p := steps()
	args := `{"metrics":["steps","weight"]}`
	for name, tc := range map[string]struct {
		cc       protocol.CallContext
		withheld bool
	}{
		"agent":              {protocol.CallContext{Origin: protocol.OriginAgent}, true},
		"plugin, for agent":  {protocol.CallContext{Origin: protocol.OriginPlugin, Via: "eat", RootOrigin: protocol.OriginAgent}, true},
		"plugin, unsaid":     {protocol.CallContext{Origin: protocol.OriginPlugin, Via: "eat"}, true},
		"plugin, for a view": {protocol.CallContext{Origin: protocol.OriginPlugin, Via: "eat", RootOrigin: protocol.RootView}, false},
		"owner":              {protocol.CallContext{Origin: protocol.OriginDevice}, false},
	} {
		res, r := call(t, p, args, tc.cc)
		if !res.OK {
			t.Fatalf("%s: %s", name, res.Error)
		}
		if _, ok := r.Get("weight"); ok == tc.withheld || (len(r.Withheld) == 1) != tc.withheld {
			t.Errorf("%s: %+v", name, r)
		}
		if _, ok := r.Get("steps"); !ok {
			t.Errorf("%s: the other metric is missing", name)
		}
	}
}
