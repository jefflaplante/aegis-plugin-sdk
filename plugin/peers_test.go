package plugin_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
	"github.com/jefflaplante/aegis-plugin-sdk/scene"
)

func peerPlugin() *plugin.Plugin {
	return &plugin.Plugin{
		Name: "eat", Version: "1", Description: "Eating.",
		Tools: []plugin.Tool{
			{Name: "open", Description: "Shared.", Effect: plugin.Read, Share: true, Origins: plugin.SharedReaders,
				Run: func(*plugin.Call) (*plugin.Result, error) { return plugin.OK("open", nil), nil }},
			{Name: "own", Description: "Not shared.", Effect: plugin.Read,
				Needs: []protocol.Need{{As: "burn", Plugin: "walk", Tool: "series", Args: map[string]any{"to": "{{args.day}}"}}},
				Run: func(c *plugin.Call) (*plugin.Result, error) {
					var v struct{ N int }
					if !c.Peer("burn").Decode(&v) {
						return plugin.OK("none: "+c.Peer("burn").Code, nil), nil
					}
					return plugin.OK("some", v), nil
				}},
		},
		Views: []plugin.View{{Name: "day", Description: "A day.",
			Needs: []protocol.Need{{As: "burn", Plugin: "walk", Tool: "series"}},
			Draw: func(v *plugin.ViewCall) (any, error) {
				return scene.Note("burn " + v.Peer("burn").Code), nil
			}}},
	}
}

func TestPeersReachHandlers(t *testing.T) {
	p := peerPlugin()
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	req := `{"protocol":1,"tool":"own","args":{},"context":{"origin":"tap"},"peers":{"burn":{"ok":true,"data":{"N":3}}}}`
	if err := p.Main([]string{"call", "own"}, strings.NewReader(req), &out); err != nil || !strings.Contains(out.String(), "some") {
		t.Errorf("call: %v %s", err, out.String())
	}
	out.Reset()
	if err := p.Main([]string{"call", "own"}, strings.NewReader(`{"protocol":1}`), &out); err != nil || !strings.Contains(out.String(), "none: not_found") {
		t.Errorf("a gateway without peers: %v %s", err, out.String())
	}
	out.Reset()
	if err := p.Main([]string{"view", "day"}, strings.NewReader(`{"protocol":1,"peers":{"burn":{"ok":false,"code":"timeout"}}}`), &out); err != nil || !strings.Contains(out.String(), "burn timeout") {
		t.Errorf("view: %v %s", err, out.String())
	}
}

func TestOnlySharedToolsAnswerPlugins(t *testing.T) {
	p := peerPlugin()
	var gated bool
	p.AgentGate = func(*plugin.Call) (*plugin.Result, error) { gated = true; return nil, nil }
	cc := protocol.CallContext{Origin: protocol.OriginPlugin, Via: "walk", RootOrigin: protocol.RootView}
	if res, _ := p.Call("own", nil, cc); res.OK {
		t.Error("a tool that is not shared answered a plugin")
	}
	if res, _ := p.Call("open", nil, cc); !res.OK || gated {
		t.Errorf("shared tool for a view: %+v, gated %v", res, gated)
	}
	cc.RootOrigin = protocol.OriginAgent
	if res, _ := p.Call("open", nil, cc); !res.OK || !gated {
		t.Errorf("shared tool for the agent must pass the gate: %+v, gated %v", res, gated)
	}
}

func TestManifestPeerRules(t *testing.T) {
	need := func(n protocol.Need) func(*protocol.Manifest) {
		return func(m *protocol.Manifest) { m.Views[0].Needs = append(m.Views[0].Needs, n) }
	}
	for want, change := range map[string]func(*protocol.Manifest){
		"only a read tool": func(m *protocol.Manifest) { m.Tools[0].Effect = "write" },
		"must include":     func(m *protocol.Manifest) { m.Tools[0].Origins = []string{"agent"} },
		"more than 4": func(m *protocol.Manifest) {
			for _, as := range []string{"a", "b", "c", "d"} {
				need(protocol.Need{As: as, Plugin: "walk", Tool: "series"})(m)
			}
		},
		"repeated name":     need(protocol.Need{As: "burn", Plugin: "walk", Tool: "series"}),
		"the plugin itself": need(protocol.Need{As: "x", Plugin: "eat", Tool: "open"}),
		"not a plugin's":    need(protocol.Need{As: "x", Plugin: "walk", Tool: ""}),
		"whole value":       need(protocol.Need{As: "x", Plugin: "walk", Tool: "t", Args: map[string]any{"a": "x {{args.b}}"}}),
		"whole value of":    need(protocol.Need{As: "x", Plugin: "walk", Tool: "t", Args: map[string]any{"a": []any{"{{args.b}}"}}}),
	} {
		p := peerPlugin()
		raw, _ := json.Marshal(p.Manifest())
		var m protocol.Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		change(&m)
		if err := m.Validate("eat"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

func TestFillNeedArgs(t *testing.T) {
	n := protocol.Need{Args: map[string]any{"marker": "{{args.key}}", "gone": "{{args.none}}", "days": 30}}
	got, _ := json.Marshal(protocol.FillNeedArgs(n, map[string]any{"key": "iron", "other": 1}))
	if string(got) != `{"days":30,"marker":"iron"}` {
		t.Errorf("got %s", got)
	}
}
