package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/pathsreport"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
	"github.com/jefflaplante/aegis-plugin-sdk/scene"
	"github.com/jefflaplante/aegis-plugin-sdk/schema"
)

var errStore = errors.New("store: row is locked")

func sample() (*Plugin, *[]string) {
	var log []string
	p := &Plugin{
		Name: "acme", Version: "1", Description: "Acme.",
		Tools: []Tool{
			{Name: "read", Description: "Read.", Effect: Read, Run: func(c *Call) (*Result, error) {
				log = append(log, "read:"+c.Origin())
				return OK("fine", nil), nil
			}},
			{Name: "write", Description: "Write.", Effect: Write, Changes: []string{"tile"},
				Input: schema.Object(map[string]any{"n": schema.Integer("A number.")}),
				Run: func(c *Call) (*Result, error) {
					var in struct {
						N int `json:"n"`
					}
					if err := c.Decode(&in); err != nil {
						return nil, err
					}
					switch in.N {
					case 1:
						return nil, Refuse("one is taken")
					case 2:
						return nil, errStore
					case 3:
						return nil, errors.New("disk on fire")
					case 4:
						return OK("named", nil, "other"), nil
					case 5:
						return nil, nil
					}
					return OK("done", nil), nil
				}},
			{Name: "mine", Description: "Owner's.", Effect: Write, Origins: OwnerOnly, Run: func(c *Call) (*Result, error) { return OK("", nil), nil }},
		},
		Views: []View{
			{Name: "tile", Title: "Tile", Description: "A tile.", Draw: func(v *ViewCall) (any, error) {
				v.Detail = "now"
				return scene.VStack(4, scene.Chip("Hot", "warn"), scene.SheetButton("o", "Open", "sheet", nil)), nil
			}},
			{Name: "sheet", Title: "Sheet", Description: "A sheet.", Sheet: true, Draw: func(v *ViewCall) (any, error) {
				return nil, Refuse("nothing to open")
			}},
		},
		Refused: func(err error) (string, bool) {
			if errors.Is(err, errStore) {
				return "the row is busy", true
			}
			return "", false
		},
		Paths: func() *pathsreport.Report { return pathsreport.New("acme", "1") },
	}
	return p, &log
}

func TestValidate(t *testing.T) {
	p, _ := sample()
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	m := p.Manifest()
	if got := m.Tools[len(m.Tools)-1].Name; got != PathsTool {
		t.Errorf("the paths tool is added last, got %s", got)
	}
	p.Tools[0].Origins = []string{"robot"}
	if err := p.Validate(); err == nil {
		t.Error("an unknown origin passed")
	}
}

func TestCall(t *testing.T) {
	p, log := sample()
	do := func(origin, tool, args string) (*Result, error) {
		return p.Call(tool, json.RawMessage(args), protocol.CallContext{Origin: origin})
	}
	if _, err := do("", "read", ""); err != nil || (*log)[0] != "read:cli" {
		t.Errorf("no origin is the command line: %v %v", *log, err)
	}
	fails := map[string][3]string{
		"unknown origin":   {"robot", "read", ``},
		"no tool named":    {"agent", "nope", ``},
		"owner's to use":   {"agent", "mine", ``},
		"may not be":       {"timer", "mine", ``},
		"one is taken":     {"tap", "write", `{"n":1}`},
		"the row is busy":  {"tap", "write", `{"n":2}`},
		"unknown argument": {"tap", "write", `{"m":1}`},
		"bad arguments":    {"tap", "write", `{"n":"x"}`},
	}
	for want, c := range fails {
		res, err := do(c[0], c[1], c[2])
		if err != nil || res.OK || !strings.Contains(res.Error, want) {
			t.Errorf("%s: want ok false with %q, got %+v %v", c, want, res, err)
		}
	}
	if _, err := do("tap", "write", `{"n":3}`); err == nil {
		t.Error("an error that is not a refusal is a protocol failure")
	}
	if res, _ := do("tap", "write", `{}`); !res.OK || strings.Join(res.Changed, ",") != "tile" {
		t.Errorf("default changed: %+v", res)
	}
	if res, _ := do("tap", "write", `{"n":4}`); strings.Join(res.Changed, ",") != "other" {
		t.Errorf("a named change is kept: %+v", res)
	}
	if res, _ := do("tap", "write", `{"n":5}`); !res.OK {
		t.Errorf("a nil result is a success: %+v", res)
	}
	if res, _ := do("tap", "read", ``); res.Changed != nil {
		t.Errorf("a read changes nothing: %+v", res)
	}
}

func TestAgentGate(t *testing.T) {
	p, log := sample()
	var gated []string
	p.TurnsMarked = true
	p.AgentGate = func(c *Call) (*Result, error) {
		gated = append(gated, c.Tool.Name)
		if !c.Attended() {
			return Failf("not while nobody is watching"), nil
		}
		return nil, nil
	}
	yes := true
	if res, _ := p.Call("read", nil, protocol.CallContext{Origin: "agent"}); res.OK {
		t.Error("an unmarked turn passed the gate")
	}
	if res, _ := p.Call("read", nil, protocol.CallContext{Origin: "agent", Interactive: &yes}); !res.OK {
		t.Error("an attended turn was refused")
	}
	p.Call("read", nil, protocol.CallContext{Origin: "tap"})
	p.Call("paths", nil, protocol.CallContext{Origin: "agent"})
	if strings.Join(gated, ",") != "read,read" || len(*log) != 2 {
		t.Errorf("only the agent is gated, never paths: %v %v", gated, *log)
	}
}

func TestView(t *testing.T) {
	p, _ := sample()
	text := func(supports ...string) (string, *protocol.ViewResult) {
		res, err := p.View(protocol.ViewRequest{View: "tile", Supports: supports})
		if err != nil || !res.OK {
			t.Fatalf("%+v %v", res, err)
		}
		raw, _ := json.Marshal(res.Root)
		return string(raw), res
	}
	if s, res := text(AllCapabilities...); !strings.Contains(s, `"chip"`) || res.Detail != "now" {
		t.Errorf("rich: %s", s)
	}
	if s, res := text(protocol.CapSheet); strings.Contains(s, `"chip"`) || !strings.Contains(s, `"o-open"`) || res.Detail != "" {
		t.Errorf("sheets only: %s", s)
	}
	if s, _ := text(); strings.Contains(s, "sheet") {
		t.Errorf("legacy: %s", s)
	}
	if s, _ := text(protocol.CapRich); strings.Contains(s, "sheet") || !strings.Contains(s, `"chip"`) {
		t.Errorf("rich without sheets: %s", s)
	}
	if res, err := p.View(protocol.ViewRequest{View: "sheet"}); err != nil || res.OK || res.Error != "nothing to open" {
		t.Errorf("a refused view: %+v %v", res, err)
	}
	if res, err := p.View(protocol.ViewRequest{View: "nope"}); err != nil || res.OK {
		t.Errorf("an unknown view: %+v %v", res, err)
	}
}

func TestMain(t *testing.T) {
	p, _ := sample()
	opened := 0
	p.Open = func() (func(), error) { opened++; return nil, nil }
	p.Check = func() error { return errors.New("not set up: run acme init") }
	run := func(stdin string, args ...string) (string, error) {
		var out bytes.Buffer
		err := p.Main(args, strings.NewReader(stdin), &out)
		return out.String(), err
	}
	if _, err := run("", "manifest"); err == nil || !strings.Contains(err.Error(), "acme init") {
		t.Errorf("a failed check fails the load: %v", err)
	}
	p.Check = nil
	out, err := run("", "manifest")
	if err != nil || protocolOf(t, out) != 1 {
		t.Fatalf("manifest: %s %v", out, err)
	}
	out, err = run(`{"protocol":1,"tool":"write","args":{"n":1},"context":{"origin":"tap"}}`, "call", "write")
	if err != nil || !strings.Contains(out, `"ok":false`) {
		t.Errorf("a tool failure is an answer, not an error: %s %v", out, err)
	}
	if _, err = run(`{"protocol":1,"tool":"write","args":{"n":3}}`, "call", "write"); err == nil {
		t.Error("a protocol failure must be an error")
	}
	for what, c := range map[string][2]string{
		"another protocol": {`{"protocol":2}`, "read"},
		"another tool":     {`{"protocol":1,"tool":"write"}`, "read"},
		"not json":         {`nope`, "read"},
	} {
		if _, err := run(c[0], "call", c[1]); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}
	before := opened
	if out, err = run(``, "call", "paths"); err != nil || opened != before {
		t.Errorf("paths opens nothing: %s %v", out, err)
	}
	if out, err = run(``, "view", "tile"); err != nil || strings.Contains(out, "chip") {
		t.Errorf("an empty request is a legacy gateway: %s %v", out, err)
	}
	if out, err = run(`{"protocol":1,"view":"tile","supports":["surface.rich.v1"]}`, "view", "tile"); err != nil || !strings.Contains(out, "chip") {
		t.Errorf("rich view: %s %v", out, err)
	}
	if _, err = run(`{"view":"sheet"}`, "view", "tile"); err == nil {
		t.Error("a request for another view was accepted")
	}
	if _, err = run("", "dance"); err == nil {
		t.Error("an unknown verb was accepted")
	}
}

func protocolOf(t *testing.T, out string) int {
	t.Helper()
	m, err := protocol.ParseManifest("acme", []byte(out))
	if err != nil {
		t.Fatal(err)
	}
	return m.Protocol
}

func TestArgsMap(t *testing.T) {
	p, _ := sample()
	c := &Call{Plugin: p, Tool: &p.Tools[1]}
	for raw, want := range map[string]string{
		``:        "",
		`null`:    "",
		`{"n":2}`: "",
		`{"m":2}`: `unknown argument "m"`,
		`[1]`:     "must be a JSON object",
		`{"n":`:   "bad arguments",
	} {
		c.Args = json.RawMessage(raw)
		args, err := c.ArgsMap()
		switch {
		case want == "" && (err != nil || args == nil):
			t.Errorf("%q: %v", raw, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%q: want %q, got %v", raw, want, err)
		}
	}
}

func TestManifestCarriesOriginsAndData(t *testing.T) {
	p, _ := sample()
	p.Tools[0].DataInMessage = true
	m := p.Manifest()
	byName := map[string]protocol.Tool{}
	for _, tool := range m.Tools {
		byName[tool.Name] = tool
	}
	if !byName["read"].DataInMessage || byName["write"].DataInMessage {
		t.Errorf("data_in_message: %+v", m.Tools)
	}
	if strings.Join(byName["mine"].Origins, ",") != "tap,cli" || byName["read"].Origins != nil {
		t.Errorf("origins: %+v", m.Tools)
	}
	// An empty, non-nil list is anyone, as the gateway reads it once the
	// wire has dropped it.
	p.Tools[2].Origins = []string{}
	if res, _ := p.Call("mine", nil, protocol.CallContext{Origin: "agent"}); !res.OK {
		t.Errorf("an empty origins list refused the agent: %+v", res)
	}
}
