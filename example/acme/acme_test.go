package acme_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/example/acme"
	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/plugintest"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

func clock() time.Time { return time.Date(2031, 3, 4, 9, 30, 0, 0, time.UTC) }

func fresh(t *testing.T) *plugin.Plugin {
	t.Setenv(protocol.EnvDataDir, "")
	t.Setenv("ACME_DIR", "")
	return acme.New(t.TempDir(), clock)
}

func call(t *testing.T, p *plugin.Plugin, origin, tool, args string) *plugin.Result {
	t.Helper()
	res, err := p.Call(tool, json.RawMessage(args), protocol.CallContext{Origin: origin})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return res
}

func TestScenesEmptyAndFilled(t *testing.T) {
	p := fresh(t)
	plugintest.CheckPlugin(t, p)
	call(t, p, "agent", "add", `{"text":"Order anvils"}`)
	call(t, p, "tap", "add", `{"text":"Paint the tunnel"}`)
	call(t, p, "tap", "complete", `{"id":"t1"}`)
	plugintest.CheckPlugin(t, p)
	plugintest.Draw(t, p, "task", map[string]any{"id": "t2"}, plugin.AllCapabilities...)
	gone := plugintest.Draw(t, p, "task", map[string]any{"id": "t99"}, plugin.AllCapabilities...)
	if raw, _ := json.Marshal(gone.Root); !strings.Contains(string(raw), "no longer") {
		t.Errorf("a sheet for a task that is gone should say so: %s", raw)
	}
}

func TestGoldenToday(t *testing.T) {
	p := fresh(t)
	call(t, p, "cli", "add", `{"text":"Order anvils"}`)
	call(t, p, "cli", "add", `{"text":"Paint the tunnel"}`)
	plugintest.Golden(t, "today-rich", plugintest.Draw(t, p, "today", nil, plugintest.Gateways["rich"]...))
	plugintest.Golden(t, "today-legacy", plugintest.Draw(t, p, "today", nil))
}

func TestCallRules(t *testing.T) {
	p := fresh(t)
	if res := call(t, p, "agent", "add", `{"text":"x","when":"now"}`); res.OK || !strings.Contains(res.Error, `unknown argument "when"`) {
		t.Errorf("a typo in the arguments: %+v", res)
	}
	res := call(t, p, "agent", "add", `{"text":"Order anvils"}`)
	if !res.OK || len(res.Changed) != 1 || res.Changed[0] != "today" {
		t.Errorf("a write that names no view redraws the tool's: %+v", res)
	}
	if res := call(t, p, "agent", "clear", `{}`); res.OK || !strings.Contains(res.Error, "the owner's to use") {
		t.Errorf("the agent calling an owner's tool: %+v", res)
	}
	if res := call(t, p, "tap", "clear", `{}`); !res.OK || len(res.Changed) != 0 {
		t.Errorf("a write that changed nothing redraws nothing: %+v", res)
	}
	if res := call(t, p, "tap", "complete", `{"id":"t9"}`); res.OK || res.Error != `no open task "t9"` {
		t.Errorf("a refusal is a tool failure: %+v", res)
	}
	if res := call(t, p, "tap", "sweep", ``); res.OK {
		t.Errorf("a tap on the timer's tool: %+v", res)
	}
	if res := call(t, p, "timer", "sweep", ``); !res.OK || res.NextTickSeconds != 3600 {
		t.Errorf("the timer's run: %+v", res)
	}
	if res := call(t, p, "agent", "paths", ``); !res.OK || !strings.Contains(res.Content, "tasks.json") {
		t.Errorf("paths: %+v", res)
	}
}

// TestThroughGateway runs the built binary the way the gateway does.
func TestThroughGateway(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the example")
	}
	g := &plugintest.Gateway{Path: plugintest.Build(t, "./cmd/acme"), Name: "acme", DataDir: t.TempDir()}
	g.Version(t, acme.Version)
	m, err := g.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Tools) != 6 || len(m.Views) != 2 {
		t.Fatalf("manifest has %d tools and %d views", len(m.Tools), len(m.Views))
	}
	res, err := g.Agent("add", map[string]any{"text": "Order anvils"}, true)
	if err != nil || !res.OK {
		t.Fatalf("add: %+v %v", res, err)
	}
	if res, err = g.Tap("complete", map[string]any{"id": "nope"}); err != nil || res.OK {
		t.Fatalf("a refusal is ok false with exit 0: %+v %v", res, err)
	}
	if res, err = g.Ingest("add", map[string]any{"text": "From the watch"}, "watch"); err != nil || !res.OK {
		t.Fatalf("ingest: %+v %v", res, err)
	}
	if res, err = g.Query("list", nil, "watch"); err != nil || !strings.Contains(res.Content, "From the watch") {
		t.Fatalf("query: %+v %v", res, err)
	}
	if _, err = g.Query("add", map[string]any{"text": "x"}, "watch"); err == nil {
		t.Fatal("a query may not name a write tool")
	}
	if res, err = g.Tick("sweep"); err != nil || res.NextTickSeconds != 3600 {
		t.Fatalf("tick: %+v %v", res, err)
	}
	// The gateway refuses an origin the tool does not list before the
	// plugin runs; one from before manifest origins leaves it to the plugin.
	if res, err = g.Agent("clear", nil, true); err != nil || res.OK || !strings.Contains(res.Error, "This is final") {
		t.Fatalf("the agent on an owner's tool: %+v %v", res, err)
	}
	old := &plugintest.Gateway{Path: g.Path, Name: "acme", DataDir: g.DataDir, Unmarked: true}
	if res, err = old.Agent("clear", nil, true); err != nil || res.OK || !strings.Contains(res.Error, "This is final") {
		t.Fatalf("the plugin's own check: %+v %v", res, err)
	}
	paths, err := g.Agent("paths", nil, false)
	if err != nil || !strings.Contains(paths.Content, g.DataDir) {
		t.Fatalf("the plugin should use the gateway's directory: %+v %v", paths, err)
	}
	view, err := g.View("today", nil)
	if err != nil || view.Detail != "2 open" || view.Span != 2 {
		t.Fatalf("view: %+v %v", view, err)
	}
	g.Legacy = true
	if view, err = g.View("today", nil); err != nil || view.Detail != "" {
		t.Fatalf("legacy view: %+v %v", view, err)
	}
	// A protocol failure: the store cannot be read.
	bad := &plugintest.Gateway{Path: g.Path, Name: "acme", Env: map[string]string{"ACME_DIR": "/dev/null/x"}}
	_, err = bad.Tap("add", map[string]any{"text": "x"})
	var perr *plugintest.Error
	if !errors.As(err, &perr) || !strings.Contains(perr.Msg, "status 1") || perr.Stderr == "" {
		t.Fatalf("want a protocol failure with stderr, got %v", err)
	}
}
