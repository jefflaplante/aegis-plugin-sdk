package plugintest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
	"github.com/jefflaplante/aegis-plugin-sdk/scene"
)

// Gateways are the gateways a view has to draw for: a current one, one
// without the bar additions, one that opens sheets but has no rich additions, and one from before
// view requests.
var Gateways = map[string][]string{
	"rich":   {protocol.CapSheet, protocol.CapRich, protocol.CapBars, protocol.CapForms},
	"nobars": {protocol.CapSheet, protocol.CapRich},
	"sheets": {protocol.CapSheet},
	"legacy": nil,
}

// Draw draws a view in process, for a gateway with the given capabilities,
// and fails the test when the view fails, when its answer breaks the
// protocol's bounds or when the scene does not pass scene.Check.
func Draw(t testing.TB, p *plugin.Plugin, view string, args map[string]any, supports ...string) *protocol.ViewResult {
	t.Helper()
	return DrawWith(t, p, view, args, nil, supports...)
}

// DrawWith is Draw with the answers to the view's needs, by `as`.
func DrawWith(t testing.TB, p *plugin.Plugin, view string, args map[string]any, peers map[string]protocol.Peer, supports ...string) *protocol.ViewResult {
	t.Helper()
	res, err := p.View(protocol.ViewRequest{Protocol: protocol.Version, View: view, Args: args, Supports: supports, Peers: peers})
	if err != nil {
		t.Fatalf("view %s: %v", view, err)
	}
	if !res.OK {
		t.Fatalf("view %s failed: %s", view, res.Error)
	}
	if err := res.Validate(); err != nil {
		t.Fatalf("view %s: %v", view, err)
	}
	m := p.Manifest()
	for _, problem := range scene.Check(res.Root, &m) {
		t.Errorf("view %s: %s", view, problem)
	}
	return res
}

// PeerData is a Peer that answered with v.
func PeerData(t testing.TB, v any) protocol.Peer {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return protocol.Peer{OK: true, Data: raw}
}

// CheckPlugin checks a plugin the way the gateway will when it loads it,
// then draws every tile for each of Gateways and checks each scene. Sheet
// views need arguments: draw them with Draw.
//
// Call it with the plugin holding nothing and again holding a little of
// everything: a scene's mistakes are often in the rows.
func CheckPlugin(t testing.TB, p *plugin.Plugin) {
	t.Helper()
	if err := p.Validate(); err != nil {
		t.Fatalf("plugin %s: %v", p.Name, err)
	}
	for _, v := range p.Views {
		if v.Sheet {
			continue
		}
		for _, name := range []string{"rich", "nobars", "sheets", "legacy"} {
			res := Draw(t, p, v.Name, nil, Gateways[name]...)
			raw, _ := json.Marshal(res.Root)
			if name != "rich" && (bytes.Contains(raw, []byte(`"bar":{`)) || bytes.Contains(raw, []byte(`"stacked":`))) {
				t.Errorf("view %s for a %s gateway still has a bar addition", v.Name, name)
			}
			if name != "rich" && name != "nobars" {
				if left := richLeft(res); left != "" {
					t.Errorf("view %s for a %s gateway still has %s", v.Name, name, left)
				}
			}
			if name == "legacy" && bytes.Contains(raw, []byte(`"sheet":`)) {
				t.Errorf("view %s for a legacy gateway still opens a sheet", v.Name)
			}
		}
	}
}

// richLeft names a rich addition a plain scene still carries.
func richLeft(res *protocol.ViewResult) string {
	if res.Detail != "" {
		return "a header detail"
	}
	raw, _ := json.Marshal(res.Root)
	for _, mark := range []string{`"style":"chip"`, `"lead":`, `"value_detail":`, `"center":`, `"highlight":`, `"kind":"dots"`} {
		if bytes.Contains(raw, []byte(mark)) {
			return strings.Trim(strings.TrimSuffix(mark, ":"), `"`)
		}
	}
	return ""
}

// Golden compares v, as indented JSON, with testdata/<name>.golden.json in
// the test's package. Run the tests with UPDATE_GOLDEN=1 to write the
// files, then read the diff: a golden file is a scene someone looked at.
//
// Keep what a golden scene shows fixed (the clock, the ids) and invented.
func Golden(t testing.TB, name string, v any) {
	t.Helper()
	got, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("golden %s: %v", name, err)
	}
	// Through a generic value, so map keys are sorted whatever built v.
	var generic any
	if err := json.Unmarshal(got, &generic); err != nil {
		t.Fatalf("golden %s: %v", name, err)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(generic); err != nil {
		t.Fatalf("golden %s: %v", name, err)
	}
	got = buf.Bytes()
	path := filepath.Join("testdata", name+".golden.json")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("golden %s: %v (run with UPDATE_GOLDEN=1 to write it)", name, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("golden %s differs from %s (UPDATE_GOLDEN=1 rewrites it)\n%s", name, path, firstDifference(string(want), string(got)))
	}
}

// firstDifference shows the first line two texts differ on.
func firstDifference(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			return "line " + itoa(i+1) + "\n  want: " + wl + "\n  got:  " + gl
		}
	}
	return ""
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
