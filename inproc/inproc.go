// Package inproc runs plugins inside the program that shows them, with no
// gateway: the app on a phone, say, links fuel, reps and vitals and calls
// them here instead of running each as a process per request.
//
//	h := inproc.New()
//	if err := h.Register(fuelembed.New(dir+"/fuel", opts), dir+"/fuel"); err != nil { ... }
//	res, err := h.Call("fuel", "query", args, protocol.CallContext{Origin: protocol.OriginTap})
//
// What the host does as Conduit does it, so a plugin cannot tell the two
// apart:
//
//   - a tool's origins are checked before it runs (and again by the SDK);
//   - write calls to one plugin run one at a time, read calls in parallel;
//   - a tool's or a view's needs are read from the other plugins before it
//     runs, with origin "plugin", `via` and `root_origin`, and the reader's
//     principal and attended marks; a read is never chained, a peer tool
//     must be a shared read, and a failed read is a code, never a failure;
//   - a call with no attended mark gets the one the origin implies.
//
// What it does differently: each plugin's store is opened once, when it is
// registered, and kept open until Close (Conduit opens it per process), and
// a panic in a tool or a draw is answered as a failure of that call instead
// of ending the program. A peer read that takes longer than PeerTimeout is
// answered with the timeout code; the read itself cannot be stopped and
// finishes on its own.
package inproc

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

// PeerTimeout bounds one read of another plugin, as the gateway does.
var PeerTimeout = 5 * time.Second

// Host holds the registered plugins.
type Host struct {
	mu      sync.RWMutex
	plugins map[string]*entry
	order   []string
}

type entry struct {
	p   *plugin.Plugin
	dir string
	// reads lists the "<plugin>.<tool>" reads the owner allows this plugin;
	// nil allows every read of a shared tool (the owner's own app, which
	// registers only plugins it ships).
	reads []string
	done  func()
	write sync.Mutex
}

// New is an empty host.
func New() *Host { return &Host{plugins: map[string]*entry{}} }

// Option changes how a plugin is registered.
type Option func(*entry)

// Reads limits what the plugin may read from the others to these
// "<plugin>.<tool>" reads, as a Conduit config entry's `reads` does.
// Without it every shared read tool may be read.
func Reads(reads ...string) Option {
	return func(e *entry) { e.reads = append([]string{}, reads...) }
}

// Register adds a plugin whose store lives in dataDir. It makes the
// directory (0700), checks the plugin as a manifest load would, runs its
// Check hook and opens its store, which stays open until Close.
func (h *Host) Register(p *plugin.Plugin, dataDir string, opts ...Option) (err error) {
	if p == nil || p.Name == "" {
		return errors.New("inproc: a plugin needs a name")
	}
	if dataDir == "" {
		return fmt.Errorf("inproc: %s: no data directory", p.Name)
	}
	defer recoverInto(&err, p.Name, "register")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("inproc: %s: %w", p.Name, err)
	}
	if err := p.Validate(); err != nil {
		return fmt.Errorf("inproc: %s: %w", p.Name, err)
	}
	if p.Check != nil {
		if err := p.Check(); err != nil {
			return fmt.Errorf("inproc: %s: %w", p.Name, err)
		}
	}
	e := &entry{p: p, dir: dataDir, done: func() {}}
	for _, o := range opts {
		o(e)
	}
	if p.Open != nil {
		done, err := p.Open()
		if err != nil {
			return fmt.Errorf("inproc: %s: opening: %w", p.Name, err)
		}
		if done != nil {
			e.done = done
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if old := h.plugins[p.Name]; old != nil {
		e.done()
		return fmt.Errorf("inproc: %s is registered already", p.Name)
	}
	h.plugins[p.Name] = e
	h.order = append(h.order, p.Name)
	return nil
}

// Close closes every plugin's store. A call after Close finds no plugin.
func (h *Host) Close() {
	h.mu.Lock()
	es := make([]*entry, 0, len(h.plugins))
	for _, name := range h.order {
		es = append(es, h.plugins[name])
	}
	h.plugins, h.order = map[string]*entry{}, nil
	h.mu.Unlock()
	for _, e := range es {
		// A write in progress finishes first.
		e.write.Lock()
		func() {
			defer func() { _ = recover() }()
			e.done()
		}()
		e.write.Unlock()
	}
}

// Names lists the registered plugins in the order they were registered.
func (h *Host) Names() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return append([]string{}, h.order...)
}

// Manifest is a registered plugin's manifest.
func (h *Host) Manifest(name string) (protocol.Manifest, bool) {
	e := h.get(name)
	if e == nil {
		return protocol.Manifest{}, false
	}
	return e.p.Manifest(), true
}

func (h *Host) get(name string) *entry {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.plugins[name]
}

// Call runs one tool of a plugin. A tool failure (bad arguments, an origin
// the tool does not take, a panic) is a result with OK false; an error is
// what a gateway would call a protocol failure.
func (h *Host) Call(name, tool string, args json.RawMessage, ctx protocol.CallContext) (*protocol.CallResult, error) {
	e := h.get(name)
	if e == nil {
		return nil, fmt.Errorf("inproc: no plugin %q", name)
	}
	if ctx.Origin == "" {
		return nil, errors.New("inproc: a call needs an origin")
	}
	t := findTool(e.p.Manifest(), tool)
	if t != nil && !protocol.OriginAllowed(t.Origins, ctx.Origin) {
		return &protocol.CallResult{OK: false, Error: protocol.OriginRefusal(tool, ctx.Origin)}, nil
	}
	if ctx.AttendedMark == nil {
		interactive := ctx.Interactive != nil && *ctx.Interactive
		a := protocol.AttendedFor(ctx.Origin, interactive)
		ctx.AttendedMark = &a
	}
	var peers map[string]protocol.Peer
	// Peers are never chained: a read made for another plugin's need runs
	// without its own.
	if t != nil && ctx.Origin != protocol.OriginPlugin && len(t.Needs) > 0 {
		peers = h.readPeers(e, t.Needs, argsMap(args), ctx)
	}
	if t != nil && t.Effect == protocol.EffectWrite {
		e.write.Lock()
		defer e.write.Unlock()
	}
	return e.call(tool, args, ctx, peers)
}

func (e *entry) call(tool string, args json.RawMessage, ctx protocol.CallContext, peers map[string]protocol.Peer) (res *protocol.CallResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			res, err = &protocol.CallResult{OK: false, Error: panicText(e.p.Name, "call "+tool, r)}, nil
		}
	}()
	res, err = e.p.CallWith(tool, args, ctx, peers)
	if err == nil && res != nil {
		if !res.OK && strings.TrimSpace(res.Error) == "" {
			res.Error = "the plugin reported a failure without a reason"
		}
		res.Error = clip(res.Error, protocol.MaxErrorChars)
	}
	return res, err
}

// View draws a view of a plugin. req.View names it; req.Peers is filled in
// here from the view's needs.
func (h *Host) View(name string, req protocol.ViewRequest) (res *protocol.ViewResult, err error) {
	e := h.get(name)
	if e == nil {
		return nil, fmt.Errorf("inproc: no plugin %q", name)
	}
	req.Protocol = protocol.Version
	var needs []protocol.Need
	for _, v := range e.p.Manifest().Views {
		if v.Name == req.View {
			needs = v.Needs
		}
	}
	attended := true
	req.Peers = h.readPeers(e, needs, req.Args, protocol.CallContext{Origin: protocol.RootView,
		Principal: protocol.PrincipalOwner, AttendedMark: &attended})
	defer func() {
		if r := recover(); r != nil {
			res, err = &protocol.ViewResult{OK: false, Error: panicText(name, "view "+req.View, r)}, nil
		}
	}()
	res, err = e.p.View(req)
	if err == nil && res != nil {
		res.Error = clip(res.Error, protocol.MaxErrorChars)
	}
	return res, err
}

// readPeers answers needs for a call of e, in parallel. Nil when there
// are none.
func (h *Host) readPeers(e *entry, needs []protocol.Need, args map[string]any, cc protocol.CallContext) map[string]protocol.Peer {
	if len(needs) == 0 {
		return nil
	}
	out := make(map[string]protocol.Peer, len(needs))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, n := range needs {
		wg.Add(1)
		go func(n protocol.Need) {
			defer wg.Done()
			p := h.askPeer(e, n, args, cc)
			mu.Lock()
			out[n.As] = p
			mu.Unlock()
		}(n)
	}
	wg.Wait()
	return out
}

func (h *Host) askPeer(e *entry, n protocol.Need, args map[string]any, cc protocol.CallContext) protocol.Peer {
	if !e.mayRead(n.Plugin, n.Tool) {
		return protocol.Peer{Code: protocol.PeerNotAllowed}
	}
	callee := h.get(n.Plugin)
	if callee == nil {
		return protocol.Peer{Code: protocol.PeerNotFound}
	}
	t := findTool(callee.p.Manifest(), n.Tool)
	if t == nil {
		return protocol.Peer{Code: protocol.PeerNotFound}
	}
	if !t.Share || t.Effect != protocol.EffectRead {
		return protocol.Peer{Code: protocol.PeerNotAllowed}
	}
	root := cc.Origin
	if cc.ForAgent() {
		root = protocol.OriginAgent
	}
	pc := protocol.CallContext{Origin: protocol.OriginPlugin, Principal: cc.Principal, Client: cc.Client,
		Interactive: cc.Interactive, AttendedMark: cc.AttendedMark, Via: e.p.Name, RootOrigin: root}
	raw, err := json.Marshal(protocol.FillNeedArgs(n, args))
	if err != nil {
		return protocol.Peer{Code: protocol.PeerFailed}
	}
	type answer struct {
		res *protocol.CallResult
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		res, err := callee.call(n.Tool, raw, pc, nil)
		ch <- answer{res, err}
	}()
	select {
	case a := <-ch:
		switch {
		case a.err != nil:
			return protocol.Peer{Code: protocol.PeerFailed}
		case !a.res.OK:
			// The peer answered, and said no.
			return protocol.Peer{Code: protocol.PeerNotAllowed}
		}
		data, err := json.Marshal(a.res.Data)
		switch {
		case err != nil:
			return protocol.Peer{Code: protocol.PeerFailed}
		case len(data) > protocol.MaxPeerBytes:
			return protocol.Peer{Code: protocol.PeerTooLarge}
		}
		return protocol.Peer{OK: true, Data: data}
	case <-time.After(PeerTimeout):
		return protocol.Peer{Code: protocol.PeerTimeout}
	}
}

func (e *entry) mayRead(plugin, tool string) bool {
	if e.reads == nil {
		return true
	}
	for _, r := range e.reads {
		if r == plugin+"."+tool {
			return true
		}
	}
	return false
}

func findTool(m protocol.Manifest, name string) *protocol.Tool {
	for i := range m.Tools {
		if m.Tools[i].Name == name {
			return &m.Tools[i]
		}
	}
	return nil
}

// argsMap reads a call's arguments for filling a need's templates.
func argsMap(raw json.RawMessage) map[string]any {
	var m map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

// panicText is the failure a panic is answered with: what panicked and
// the innermost frames of the plugin's own code, without a value from the
// data (a panic's value is the plugin's message, kept short).
func panicText(plugin, what string, r any) string {
	msg := fmt.Sprint(r)
	if len(msg) > 200 {
		msg = msg[:200]
	}
	return fmt.Sprintf("%s: %s failed inside the plugin (%s). %s", plugin, what, msg, frames(debug.Stack()))
}

// frames keeps a stack's function lines, the first few after the panic.
func frames(stack []byte) string {
	var out []string
	after := false
	for _, line := range strings.Split(string(stack), "\n") {
		if strings.HasPrefix(line, "panic(") {
			after = true
			continue
		}
		if !after || strings.HasPrefix(line, "\t") || line == "" {
			continue
		}
		if i := strings.LastIndex(line, "("); i > 0 {
			line = line[:i]
		}
		out = append(out, line)
		if len(out) == 4 {
			break
		}
	}
	return "At " + strings.Join(out, " < ")
}

func recoverInto(err *error, plugin, what string) {
	if r := recover(); r != nil {
		*err = errors.New(panicText(plugin, what, r))
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
