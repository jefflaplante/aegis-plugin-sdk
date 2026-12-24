package inproc

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
	"github.com/jefflaplante/aegis-plugin-sdk/scene"
)

type fixture struct {
	opens, closes atomic.Int32
	inWrite       atomic.Int32
	maxWrites     atomic.Int32
	lastPeerCtx   protocol.CallContext
	mu            sync.Mutex
}

func (f *fixture) source() *plugin.Plugin {
	return &plugin.Plugin{
		Name: "source", Version: "1", Description: "Figures to share.",
		Tools: []plugin.Tool{
			{Name: "series", Description: "Shared figures.", Effect: plugin.Read, Share: true, Origins: plugin.SharedReaders,
				Run: func(c *plugin.Call) (*plugin.Result, error) {
					f.mu.Lock()
					f.lastPeerCtx = c.Context
					f.mu.Unlock()
					var a struct {
						Day string `json:"day"`
					}
					if err := c.Decode(&a); err != nil {
						return nil, err
					}
					return plugin.OK("ok", map[string]any{"day": a.Day, "n": 7}), nil
				}},
			{Name: "private", Description: "Not shared.", Effect: plugin.Read,
				Run: func(c *plugin.Call) (*plugin.Result, error) { return plugin.OK("p", 1), nil }},
		},
		Open: func() (func(), error) {
			f.opens.Add(1)
			return func() { f.closes.Add(1) }, nil
		},
	}
}

func (f *fixture) reader() *plugin.Plugin {
	need := protocol.Need{As: "figs", Plugin: "source", Tool: "series", Args: map[string]any{"day": "{{args.day}}"}}
	return &plugin.Plugin{
		Name: "reader", Version: "1", Description: "Reads the source.",
		Tools: []plugin.Tool{
			{Name: "look", Description: "Reads a peer.", Effect: plugin.Read, Needs: []protocol.Need{need},
				Input: map[string]any{"type": "object", "properties": map[string]any{"day": map[string]any{"type": "string"}}},
				Run: func(c *plugin.Call) (*plugin.Result, error) {
					p := c.Peer("figs")
					return plugin.OK("looked", map[string]any{"ok": p.OK, "code": p.Code, "data": p.Data}), nil
				}},
			{Name: "secret", Description: "Owner only.", Effect: plugin.Write, Origins: plugin.OwnerOnly,
				Run: func(c *plugin.Call) (*plugin.Result, error) { return plugin.OK("done", nil), nil }},
			{Name: "slow_write", Description: "A write that takes a while.", Effect: plugin.Write,
				Run: func(c *plugin.Call) (*plugin.Result, error) {
					n := f.inWrite.Add(1)
					for {
						m := f.maxWrites.Load()
						if n <= m || f.maxWrites.CompareAndSwap(m, n) {
							break
						}
					}
					time.Sleep(20 * time.Millisecond)
					f.inWrite.Add(-1)
					return plugin.OK("w", nil), nil
				}},
			{Name: "boom", Description: "Panics.", Effect: plugin.Read,
				Run: func(c *plugin.Call) (*plugin.Result, error) {
					var m map[string]int
					m["x"] = 1
					return nil, nil
				}},
		},
		Views: []plugin.View{
			{Name: "tile", Title: "Tile", Description: "Draws the peer.", Needs: []protocol.Need{need},
				Draw: func(v *plugin.ViewCall) (any, error) {
					if v.Peer("figs").OK {
						return scene.Note("peer ok"), nil
					}
					return scene.Note("no peer"), nil
				}},
			{Name: "crash", Title: "Crash", Description: "Panics.",
				Draw: func(v *plugin.ViewCall) (any, error) { panic("drawing went wrong") }},
		},
	}
}

func newHost(t *testing.T, f *fixture, opts ...Option) *Host {
	t.Helper()
	h := New()
	dir := t.TempDir()
	if err := h.Register(f.source(), dir+"/source"); err != nil {
		t.Fatal(err)
	}
	if err := h.Register(f.reader(), dir+"/reader", opts...); err != nil {
		t.Fatal(err)
	}
	return h
}

func data(t *testing.T, res *protocol.CallResult) map[string]any {
	t.Helper()
	b, _ := json.Marshal(res.Data)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func TestStoreOpensOnceAndClosesOnClose(t *testing.T) {
	f := &fixture{}
	h := newHost(t, f)
	for i := 0; i < 3; i++ {
		if _, err := h.Call("source", "series", nil, protocol.CallContext{Origin: protocol.OriginTap}); err != nil {
			t.Fatal(err)
		}
	}
	if f.opens.Load() != 1 || f.closes.Load() != 0 {
		t.Fatalf("opens %d closes %d, want 1 and 0", f.opens.Load(), f.closes.Load())
	}
	h.Close()
	if f.closes.Load() != 1 {
		t.Fatalf("closes %d after Close, want 1", f.closes.Load())
	}
	if _, err := h.Call("source", "series", nil, protocol.CallContext{Origin: protocol.OriginTap}); err == nil {
		t.Fatal("a call after Close found the plugin")
	}
}

func TestOriginsAreEnforced(t *testing.T) {
	h := newHost(t, &fixture{})
	res, err := h.Call("reader", "secret", nil, protocol.CallContext{Origin: protocol.OriginAgent})
	if err != nil || res.OK || !strings.Contains(res.Error, "not available to the agent") {
		t.Fatalf("agent call of an owner-only tool: %+v %v", res, err)
	}
	res, err = h.Call("reader", "secret", nil, protocol.CallContext{Origin: protocol.OriginTap})
	if err != nil || !res.OK {
		t.Fatalf("tap call: %+v %v", res, err)
	}
	if _, err := h.Call("reader", "secret", nil, protocol.CallContext{}); err == nil {
		t.Fatal("a call without an origin was run")
	}
}

func TestNeedsAreReadInTheHost(t *testing.T) {
	f := &fixture{}
	h := newHost(t, f)
	interactive := true
	res, err := h.Call("reader", "look", json.RawMessage(`{"day":"2026-12-24"}`),
		protocol.CallContext{Origin: protocol.OriginAgent, Principal: protocol.PrincipalOwner, Interactive: &interactive})
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	d := data(t, res)
	if d["ok"] != true {
		t.Fatalf("peer not read: %v", d)
	}
	if got := d["data"].(map[string]any)["day"]; got != "2026-12-24" {
		t.Fatalf("template not filled: %v", got)
	}
	pc := f.lastPeerCtx
	if pc.Origin != protocol.OriginPlugin || pc.Via != "reader" || pc.RootOrigin != protocol.OriginAgent ||
		pc.AttendedMark == nil || !*pc.AttendedMark {
		t.Fatalf("peer context: %+v", pc)
	}
}

func TestNeedsHonourReadsAndSharing(t *testing.T) {
	h := newHost(t, &fixture{}, Reads("source.other"))
	res, _ := h.Call("reader", "look", nil, protocol.CallContext{Origin: protocol.OriginTap})
	if d := data(t, res); d["code"] != protocol.PeerNotAllowed {
		t.Fatalf("read without consent: %v", d)
	}
}

func TestViewReadsItsNeeds(t *testing.T) {
	h := newHost(t, &fixture{})
	res, err := h.View("reader", protocol.ViewRequest{View: "tile", Supports: plugin.AllCapabilities})
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	b, _ := json.Marshal(res.Root)
	if !strings.Contains(string(b), "peer ok") {
		t.Fatalf("view drew without its peer: %s", b)
	}
}

func TestWritesRunOneAtATime(t *testing.T) {
	f := &fixture{}
	h := newHost(t, f)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = h.Call("reader", "slow_write", nil, protocol.CallContext{Origin: protocol.OriginTap})
		}()
	}
	wg.Wait()
	if f.maxWrites.Load() != 1 {
		t.Fatalf("%d writes ran at once", f.maxWrites.Load())
	}
}

func TestPanicIsAFailureNotACrash(t *testing.T) {
	h := newHost(t, &fixture{})
	res, err := h.Call("reader", "boom", nil, protocol.CallContext{Origin: protocol.OriginTap})
	if err != nil || res.OK || !strings.Contains(res.Error, "failed inside the plugin") {
		t.Fatalf("call: %+v %v", res, err)
	}
	vr, err := h.View("reader", protocol.ViewRequest{View: "crash"})
	if err != nil || vr.OK || !strings.Contains(vr.Error, "drawing went wrong") {
		t.Fatalf("view: %+v %v", vr, err)
	}
	// The host still answers.
	if res, _ := h.Call("source", "series", nil, protocol.CallContext{Origin: protocol.OriginTap}); !res.OK {
		t.Fatalf("after a panic: %+v", res)
	}
}
