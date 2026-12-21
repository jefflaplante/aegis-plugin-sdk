package plugin

import (
	"bytes"
	"encoding/json"
	"os"
	"sort"
	"strings"

	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

// Call is one call of a tool.
type Call struct {
	Plugin *Plugin
	Tool   *Tool
	// Args is the call's arguments as the gateway sent them. Use Decode.
	Args    json.RawMessage
	Context protocol.CallContext
	// Peers are the answers to the tool's Needs. Use Peer.
	Peers map[string]protocol.Peer
}

// Peer is the answer to the need called as. A gateway that sent none (an
// older one, or none at all) reads as protocol.PeerNotFound.
func (c *Call) Peer(as string) protocol.Peer { return peer(c.Peers, as) }

func peer(peers map[string]protocol.Peer, as string) protocol.Peer {
	if p, ok := peers[as]; ok {
		return p
	}
	return protocol.Peer{Code: protocol.PeerNotFound}
}

// ForAgent reports whether the answer can reach the model: the agent
// called, or another plugin reads for a call of the agent's.
func (c *Call) ForAgent() bool { return c.Context.ForAgent() }

// Origin is where the call came from; never empty.
func (c *Call) Origin() string { return c.Context.Origin }

// Attended reports whether a person is watching this call
// (protocol.CallContext.Attended, with the plugin's TurnsMarked).
func (c *Call) Attended() bool { return c.Context.Attended(c.Plugin.TurnsMarked) }

// Marked is the interactive flag as an access log should keep it
// (protocol.CallContext.Marked).
func (c *Call) Marked() *bool { return c.Context.Marked(c.Plugin.TurnsMarked) }

// Decode reads the arguments into a struct, strictly: a field the struct
// does not have is an error the caller can fix, not something to drop. The
// error is a Refusal, so a handler can return it as it is.
func (c *Call) Decode(into any) error { return Decode(c.Args, into) }

// ArgsMap reads the arguments as a map, for a plugin that works from its
// tools' schemas and not from a struct per tool. It is as strict as
// Decode: an argument the tool's schema does not name is refused. Numbers
// are float64.
func (c *Call) ArgsMap() (map[string]any, error) {
	raw := bytes.TrimSpace(c.Args)
	if len(raw) == 0 || string(raw) == "null" {
		return map[string]any{}, nil
	}
	if raw[0] != '{' {
		return nil, Refuse("bad arguments: the arguments must be a JSON object")
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, Refuse("bad arguments: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	props, _ := c.Tool.Input["properties"].(map[string]any)
	unknown := make([]string, 0)
	for name := range args {
		if _, ok := props[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, Refuse("unknown argument %q", unknown[0])
	}
	return args, nil
}

// Decode reads a JSON object into a struct, refusing fields the struct
// does not have. Absent and null arguments read as an empty object. The
// error is a Refusal.
func Decode(raw json.RawMessage, into any) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		msg := err.Error()
		if strings.HasPrefix(msg, "json: unknown field ") {
			return Refuse("unknown argument %s", strings.TrimPrefix(msg, "json: unknown field "))
		}
		return Refuse("bad arguments: %s", strings.TrimPrefix(msg, "json: "))
	}
	if dec.More() {
		return Refuse("bad arguments: more than one JSON value")
	}
	return nil
}

// TurnsMarkedFromEnv reads a variable the owner sets in the plugin's
// config entry (FUEL_INTERACTIVE, say) to tell it the gateway marks the
// turns a person is in: "1" is yes. See Plugin.TurnsMarked.
func TurnsMarkedFromEnv(name string) bool { return os.Getenv(name) == "1" }

// Call runs one tool. An error return is a protocol failure; everything a
// caller can fix comes back as a result with ok false.
//
// It does not run the Open hook: Main does that around it. A program that
// calls it from its own command line runs Open itself.
func (p *Plugin) Call(name string, args json.RawMessage, ctx protocol.CallContext) (*Result, error) {
	return p.CallWith(name, args, ctx, nil)
}

// CallWith is Call with the answers to the tool's needs.
func (p *Plugin) CallWith(name string, args json.RawMessage, ctx protocol.CallContext, peers map[string]protocol.Peer) (*Result, error) {
	if ctx.Origin == "" {
		// Run by hand, without a gateway.
		ctx.Origin = protocol.OriginCLI
	}
	if !protocol.KnownOrigin(ctx.Origin) {
		return Failf("unknown origin %q", ctx.Origin), nil
	}
	t := p.tool(name)
	if t == nil {
		return Failf("%s has no tool named %q", p.Name, name), nil
	}
	if !protocol.OriginAllowed(t.Origins, ctx.Origin) {
		return Failf("%s", protocol.OriginRefusal(name, ctx.Origin)), nil
	}
	if ctx.Origin == protocol.OriginPlugin && !t.Share {
		return Failf("%s is not shared with other plugins", name), nil
	}
	c := &Call{Plugin: p, Tool: t, Args: args, Context: ctx, Peers: peers}
	if c.ForAgent() && t.Name != PathsTool && p.AgentGate != nil {
		if refusal, err := p.AgentGate(c); err != nil || refusal != nil {
			return p.settle(t, refusal, err)
		}
	}
	res, err := t.Run(c)
	return p.settle(t, res, err)
}

// settle turns a handler's return into the call's answer.
func (p *Plugin) settle(t *Tool, res *Result, err error) (*Result, error) {
	if err != nil {
		if reason, ok := p.refusal(err); ok {
			return Failf("%s", reason), nil
		}
		return nil, err
	}
	if res == nil {
		res = &Result{OK: true}
	}
	if res.OK && t.Effect == Write && res.Changed == nil {
		res.Changed = t.Changes
	}
	return res, nil
}
