package plugin

import (
	"bytes"
	"encoding/json"
	"os"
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
}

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
func (p *Plugin) Call(name string, args json.RawMessage, ctx protocol.CallContext) (*Result, error) {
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
	if !allowed(t.Origins, ctx.Origin) {
		if ctx.Origin == protocol.OriginAgent {
			return Failf("%s is the owner's to use: it is not available to the agent. This is final; do not look for another way. Say what you would change and let the owner do it.", name), nil
		}
		return Failf("%s may not be called from origin %s", name, ctx.Origin), nil
	}
	c := &Call{Plugin: p, Tool: t, Args: args, Context: ctx}
	if ctx.Origin == protocol.OriginAgent && t.Name != PathsTool && p.AgentGate != nil {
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
