// Package plugin serves the Conduit plugin protocol for a program that
// describes itself as a Plugin: its tools, its views and a few hooks.
//
//	p := &plugin.Plugin{
//		Name: "acme", Version: version, Description: "Acme task lists.",
//		Tools: []plugin.Tool{{
//			Name: "add", Description: "Add a task.", Effect: plugin.Write, Changes: []string{"today"},
//			Input: schema.Object(map[string]any{"text": schema.String("What to do.")}, "text"),
//			Run:   add,
//		}},
//		Views: []plugin.View{{Name: "today", Title: "Today", Description: "Today's open tasks.", Draw: today}},
//	}
//	// in the `acme conduit` command:
//	err := p.Main(args, os.Stdin, os.Stdout)
//
// What the package decides for every plugin, so that they do not drift:
//
//   - who may call a tool (Tool.Origins), with one wording for the agent;
//   - that arguments are decoded strictly, so a model's typo is reported;
//   - what is a tool failure (ok false, exit 0: a Refusal) and what is a
//     protocol failure (any other error, a non-zero exit);
//   - that a write which says nothing about what it changed redraws the
//     views its tool declares;
//   - that a view drawn for a gateway without the rich scene additions is
//     rewritten for it (scene.Plain);
//   - the `paths` tool.
package plugin

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jefflaplante/aegis-plugin-sdk/pathsreport"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
	"github.com/jefflaplante/aegis-plugin-sdk/schema"
)

// The effects a tool declares.
const (
	Read  = protocol.EffectRead
	Write = protocol.EffectWrite
)

// Result is the answer to a call.
type Result = protocol.CallResult

// Sets of origins for Tool.Origins. An empty set lets anyone call.
var (
	// Anyone may call: the agent, the owner's taps, the command line, the
	// owner's devices and the timer.
	Anyone []string
	// Readers are the callers a person or a model is behind.
	Readers = []string{protocol.OriginAgent, protocol.OriginTap, protocol.OriginCLI}
	// OwnerOnly is the owner's own hand: a setting, a wipe.
	OwnerOnly = []string{protocol.OriginTap, protocol.OriginCLI}
	// OwnerHands is OwnerOnly and the owner's devices.
	OwnerHands = []string{protocol.OriginTap, protocol.OriginCLI, protocol.OriginDevice}
	// Uploaders take what a device posts to the ingest endpoint.
	Uploaders = []string{protocol.OriginDevice, protocol.OriginCLI}
	// Editors may change what the plugin plans, but not by a tap.
	Editors = []string{protocol.OriginAgent, protocol.OriginCLI, protocol.OriginDevice}
	// Exporters hand data out as a file: the agent and the command line.
	Exporters = []string{protocol.OriginAgent, protocol.OriginCLI}
	// TimerOnly is the gateway's timer, and the command line to try it.
	TimerOnly = []string{protocol.OriginTimer, protocol.OriginCLI}
	// CLIOnly is a person at a terminal.
	CLIOnly = []string{protocol.OriginCLI}
	// SharedReaders may call a read tool that other plugins share too.
	SharedReaders = []string{protocol.OriginAgent, protocol.OriginTap, protocol.OriginCLI, protocol.OriginDevice, protocol.OriginPlugin}
)

// PathsTool is the name of the tool Plugin.Paths adds.
const PathsTool = "paths"

// Handler runs one tool.
//
// Return a result built with OK for a success. For something the caller
// can fix (bad arguments, an id that is not there, a switch that is off)
// return Failf(...), or an error made with Refuse: both are the tool
// failure {"ok": false, "error": ...} with exit status 0. Any other error
// is a protocol failure: the plugin exits non-zero and the gateway reports
// the end of stderr. The difference reaches a device: a refused upload is
// not sent again, a failed one is.
type Handler func(c *Call) (*Result, error)

// Tool is one tool of the plugin.
type Tool struct {
	Name        string
	Description string
	// Input is the JSON Schema of the arguments; see the schema package.
	// Nil is a tool without arguments.
	Input map[string]any
	// Effect is Read or Write.
	Effect string
	// Changes names the views a successful call may change. A write that
	// succeeds without naming what it changed is taken to have changed
	// these.
	Changes []string
	// Origins lists who may call the tool; empty is anyone. The gateway
	// refuses a call from an origin the tool does not list before the
	// plugin runs, and Call checks again itself, so a tool stays gated
	// even under a gateway that predates the field. Use the origin sets
	// above.
	Origins []string
	// DataInMessage asks the gateway to render the call's `data` for the
	// model alongside the text, for tools whose useful answer lives in
	// the structured result (a search's hits, a day's totals). It does
	// not excuse an empty text: the text is still what a person reads.
	DataInMessage bool
	// Share offers a read tool to other plugins (protocol.Tool.Share).
	// Origins, when it lists any, must include protocol.OriginPlugin.
	Share bool
	// Needs is what the gateway reads from other plugins before this tool
	// runs; the handler finds the answers with Call.Peer.
	Needs []protocol.Need
	// Arg names the argument the plugin's own command line also takes as
	// its first plain argument (`acme complete <id>`), for a program that
	// builds its commands from its tools. The protocol does not use it.
	Arg string
	Run Handler
}

func (t *Tool) wire() protocol.Tool {
	input := t.Input
	if input == nil {
		input = schema.None()
	}
	return protocol.Tool{Name: t.Name, Description: t.Description, InputSchema: input, Effect: t.Effect, Changes: t.Changes,
		DataInMessage: t.DataInMessage, Origins: t.Origins, Share: t.Share, Needs: t.Needs}
}

// View is one view of the plugin: a home tile, or a sheet.
type View struct {
	Name        string
	Title       string
	Description string
	// Sheet marks a view that a row or a button opens with arguments.
	Sheet bool
	// Personal marks a view of one person's own records, which the gateway
	// never shares with the household (protocol.View.Personal).
	Personal bool
	// Span is how many columns wide the tile starts on a wide layout (1 to
	// 4), Column the column of a wide page it stacks in. Zero leaves
	// either to the gateway.
	Span, Column int
	// Needs is what the gateway reads from other plugins before the view
	// is drawn; the draw finds the answers with ViewCall.Peer.
	Needs []protocol.Need
	// Draw returns the scene's root node. It draws the scene in full: the
	// package rewrites it for a gateway without the rich additions. A view
	// with nothing to show still draws, as a sentence (scene.Note). An
	// error made with Refuse is the view's failure {"ok": false}; any
	// other error is a protocol failure.
	Draw func(v *ViewCall) (root any, err error)
}

// Plugin is a program's side of the protocol.
type Plugin struct {
	// Name is the plugin's name in the gateway's config and the prefix of
	// its tools there (acme_add).
	Name        string
	Version     string
	Description string
	// Guide is Markdown for the agent's prompt: when to use the tools, id
	// formats, conventions. At most 4000 characters.
	Guide string
	Tools []Tool
	Views []View
	// SignIn names the tool that signs a person in from their own chat
	// (protocol.Manifest.SignIn).
	SignIn string

	// TurnsMarked says the gateway marks a turn a person is in with
	// `interactive: true` and leaves the mark off every other turn, so an
	// agent call with no mark is unattended. Without it a call with no
	// mark counts as attended: a gateway from before the mark sends none,
	// and refusing everything there would be wrong. See TurnsMarkedFromEnv.
	TurnsMarked bool

	// Check runs before the manifest is printed. An error fails the load,
	// so the gateway reports the plugin as not loaded with this message
	// and the agent never gets tools that cannot work (a journal that was
	// never set up, a board that is not configured). It should create
	// nothing.
	Check func() error
	// Open runs before every call except `paths`, and before every view:
	// open the store, take what the handlers need. The function it
	// returns, when not nil, runs after the answer is written.
	Open func() (done func(), err error)
	// AgentGate runs before a tool the agent calls, except `paths`: apply
	// the owner's switches and write the access log. A result is the
	// refusal to answer with; nil lets the call through. It runs too when
	// another plugin reads for a call of the agent's (Call.ForAgent). A
	// tap, the command line and a device are the owner.
	AgentGate func(c *Call) (*Result, error)
	// Refused says whether an error from a handler or a draw is something
	// the caller can fix, and gives the sentence to say. It is for a
	// store's own error type; errors made with Refuse need no hook.
	Refused func(err error) (reason string, ok bool)
	// Paths builds the report of the `paths` tool, which the package then
	// adds: which files a run uses and what chose them. It must open,
	// lock and create nothing. See the datadir package.
	Paths func() *pathsreport.Report
}

// Refusal is an error the caller can fix. It is answered as a tool
// failure, not as a protocol failure.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return r.Reason }

// Refuse makes a Refusal.
func Refuse(format string, args ...any) error {
	return &Refusal{Reason: fmt.Sprintf(format, args...)}
}

// Failf is a tool failure: {"ok": false, "error": ...}.
func Failf(format string, args ...any) *Result {
	return &Result{OK: false, Error: fmt.Sprintf(format, args...)}
}

// OK is a success. content is Markdown for the model, data the structured
// result, changed the views the call changed.
func OK(content string, data any, changed ...string) *Result {
	return &Result{OK: true, Content: content, Data: data, Changed: changed}
}

// refusal turns an error into a tool failure when it is one.
func (p *Plugin) refusal(err error) (string, bool) {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Reason, true
	}
	if p.Refused != nil {
		return p.Refused(err)
	}
	return "", false
}

func (p *Plugin) pathsTool() Tool {
	return Tool{
		Name: PathsTool,
		Description: fmt.Sprintf("Where %[1]s keeps its files and what chose each place: the directories and files a run uses, "+
			"the environment variables consulted, and any second %[1]s store found on this machine. For checking that "+
			"the command line and the plugin use one store. Shows no secret and none of the data; reads only.", p.Name),
		Effect: Read,
		Run: func(c *Call) (*Result, error) {
			if err := c.Decode(&struct{}{}); err != nil {
				return nil, err
			}
			r := p.Paths()
			return OK(r.Text(), r), nil
		},
	}
}

// tools is Tools with the `paths` tool when the plugin reports its paths.
func (p *Plugin) tools() []Tool {
	if p.Paths == nil {
		return p.Tools
	}
	for _, t := range p.Tools {
		if t.Name == PathsTool {
			return p.Tools
		}
	}
	return append(append([]Tool{}, p.Tools...), p.pathsTool())
}

func (p *Plugin) tool(name string) *Tool {
	ts := p.tools()
	for i := range ts {
		if ts[i].Name == name {
			return &ts[i]
		}
	}
	return nil
}

func (p *Plugin) view(name string) *View {
	for i := range p.Views {
		if p.Views[i].Name == name {
			return &p.Views[i]
		}
	}
	return nil
}

// Manifest describes the plugin to the gateway. Its tools are the plugin's
// own and the `paths` tool when the plugin reports its paths: a program
// that builds its command line from its tools reads them here.
func (p *Plugin) Manifest() protocol.Manifest {
	m := protocol.Manifest{Protocol: protocol.Version, Name: p.Name, Version: p.Version,
		Description: p.Description, Guide: p.Guide, SignIn: p.SignIn}
	for _, t := range p.tools() {
		m.Tools = append(m.Tools, t.wire())
	}
	for _, v := range p.Views {
		m.Views = append(m.Views, protocol.View{Name: v.Name, Title: v.Title, Description: v.Description, Sheet: v.Sheet, Personal: v.Personal, Needs: v.Needs})
	}
	return m
}

// Validate checks the plugin as the gateway will check its manifest, and
// what the gateway cannot see: that every tool has a handler and every
// view a draw. Call it from a test.
func (p *Plugin) Validate() error {
	m := p.Manifest()
	if err := m.Validate(""); err != nil {
		return err
	}
	for _, t := range p.tools() {
		if t.Run == nil {
			return fmt.Errorf("tool %s has no handler", t.Name)
		}
	}
	for _, v := range p.Views {
		if v.Draw == nil {
			return fmt.Errorf("view %s has no draw", v.Name)
		}
		if v.Span < 0 || v.Span > 4 || v.Column < 0 || v.Column > 4 {
			return fmt.Errorf("view %s: span and column are 1 to 4", v.Name)
		}
	}
	return nil
}

func names[T any](list []T, name func(T) string) string {
	out := make([]string, 0, len(list))
	for _, x := range list {
		out = append(out, name(x))
	}
	return strings.Join(out, ", ")
}
