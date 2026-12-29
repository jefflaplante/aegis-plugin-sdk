// Package protocol holds the wire types of the Conduit plugin protocol,
// version 1, as a plugin sees them.
//
// Conduit runs a plugin as a short-lived process, once per request:
//
//	<plugin> conduit manifest       Manifest on stdout
//	<plugin> conduit call <tool>    CallRequest on stdin, CallResult on stdout
//	<plugin> conduit view <name>    ViewRequest on stdin, ViewResult on stdout
//
// A tool failure (bad arguments, a switch that is off) is a CallResult with
// ok false and exit status 0. A non-zero exit means the protocol itself
// failed; Conduit then reports the end of stderr.
//
// The contract is Conduit's docs/plugins.md; the gateway's side of these
// types is its internal/plugins/protocol.go. This package has no
// dependencies beyond the standard library.
package protocol

import (
	"encoding/json"
	"os"
	"strings"
)

// Version is the plugin protocol this package speaks.
const Version = 1

// Environment variables the gateway sets for every run of a plugin.
const (
	// EnvPlugin is the plugin's name in the gateway's config.
	EnvPlugin = "CONDUIT_PLUGIN"
	// EnvProtocol is the protocol version the gateway speaks.
	EnvProtocol = "CONDUIT_PLUGIN_PROTOCOL"
	// EnvDataDir is the plugin's private directory. It is set only for a
	// config entry with "private_data": true.
	EnvDataDir = "CONDUIT_PLUGIN_DATA"
	// EnvMember names the household member a plugin's instance belongs to,
	// "m_alice". The gateway sets it only for an instance that is a
	// member's own (config entry `"members": "own"`), with that member's
	// private directory in EnvDataDir; the owner's instance never has it.
	EnvMember = "CONDUIT_PLUGIN_MEMBER"
	// EnvGatewayDataDir is the gateway's own data directory. The gateway
	// does not pass it to a plugin; a person's shell may have it.
	EnvGatewayDataDir = "CONDUIT_DATA_DIR"
)

// Bounds the gateway puts on what a plugin declares and returns.
const (
	MaxManifestBytes    = 256 << 10
	MaxResultBytes      = 1 << 20
	MaxStderrBytes      = 8 << 10
	MaxTools            = 64
	MaxViews            = 24
	MaxDescriptionChars = 1024
	MaxGuideChars       = 4000
	MaxSchemaBytes      = 16 << 10
	MaxErrorChars       = 2000
	// MaxIngestDataBytes bounds the `data` of an ingest call's answer, which
	// then has IngestEnvelopeBytes beside it for the rest of the result.
	MaxIngestDataBytes  = 1 << 20
	IngestEnvelopeBytes = 64 << 10
	// MaxIngestBodyBytes is the largest body a config entry may let a device
	// post to the ingest or query endpoint.
	MaxIngestBodyBytes = 4 << 20
	// MaxRequestBytes is what a plugin should be ready to read from stdin:
	// the largest ingest body plus the request around it.
	MaxRequestBytes = 5 << 20
	// MaxDetailChars bounds a view's header detail.
	MaxDetailChars = 40
	// MaxNeeds bounds what one tool or view may ask of other plugins.
	MaxNeeds = 4
	// MaxPeerBytes bounds the data of one peer's answer.
	MaxPeerBytes = 256 << 10
)

// The effects a tool declares.
const (
	EffectRead  = "read"
	EffectWrite = "write"
)

// Manifest describes the plugin to Conduit.
type Manifest struct {
	Protocol    int    `json:"protocol"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	// Guide is Markdown for the agent: when to use the tools and how the
	// domain works. Conduit adds it to the owner's system prompt once.
	Guide string `json:"guide,omitempty"`
	Tools []Tool `json:"tools"`
	Views []View `json:"views,omitempty"`
	// SignIn names the tool that signs a person in to an outside service
	// (Google, say) from their own chat. Conduit runs it only when that
	// person sends `/plugins signin <plugin> <text>`, with {"text": "..."}
	// and the origin cli, on their own instance, and shows them the answer
	// itself: neither the text nor the answer reaches the model or the
	// history, and the agent is never offered the tool. It must be a write
	// tool whose only origin is cli.
	SignIn string `json:"sign_in,omitempty"`
}

// Tool is one callable operation.
type Tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// InputSchema is a JSON Schema object for the call's args.
	InputSchema map[string]any `json:"input_schema"`
	// Effect is EffectRead (no change to any data) or EffectWrite.
	Effect string `json:"effect"`
	// Changes names the views a successful call may change, so Conduit can
	// redraw the tiles that show them.
	Changes []string `json:"changes,omitempty"`
	// DataInMessage asks Conduit to render the call's `data` for the model
	// alongside the text. Set it on tools whose useful answer lives in the
	// structured result (a search's hits, a day's totals): without it, a
	// tool that returns only a count in the text leaves the model blind.
	// The text still carries everything a caller reads; this only adds
	// the JSON.
	DataInMessage bool `json:"data_in_message,omitempty"`
	// Origins is who may call the tool, as origin names (see the origin
	// constants). Empty lets anyone call. Conduit refuses a call
	// from an origin the tool does not list before the plugin runs, and
	// the plugin checks again itself.
	Origins []string `json:"origins,omitempty"`
	// Share offers the tool to other plugins: the gateway may run it to
	// answer another plugin's Need, with OriginPlugin. Only a read tool
	// may be shared, and one that lists origins must list OriginPlugin.
	// A gateway from before peer reads refuses a manifest that names that
	// origin.
	Share bool `json:"share,omitempty"`
	// Needs is what the gateway reads from other plugins before it runs
	// this tool, at most MaxNeeds. The answers are CallRequest.Peers.
	Needs []Need `json:"needs,omitempty"`
}

// Need is one read of another plugin's shared tool that the gateway makes
// for a tool or a view before it runs it. The plugin never calls back into
// the gateway. The owner consents to each read in the config entry
// (`"reads": ["vitals.series"]`); one they did not list comes back with
// PeerNotAllowed.
type Need struct {
	// As names the answer in Peers.
	As string `json:"as"`
	// Plugin and Tool name the peer's shared tool, without a prefix.
	Plugin string `json:"plugin"`
	Tool   string `json:"tool"`
	// Args are the arguments. A string value that is exactly
	// "{{args.<name>}}" is replaced by the caller's (or the sheet's)
	// argument of that name, and left out when there is none. Nothing else
	// is a template.
	Args map[string]any `json:"args,omitempty"`
}

// The codes of a Peer that is not OK.
const (
	PeerNotAllowed = "not_allowed" // no consent, not shared, or the peer refused
	PeerNotFound   = "not_found"   // the peer is not loaded or has no such tool
	PeerTimeout    = "timeout"
	PeerTooLarge   = "too_large"
	PeerFailed     = "failed"
)

// Peer is the answer to one Need. A read that failed has a Code and no
// Data: leave its part out, with a note. It is never a reason to fail.
type Peer struct {
	OK   bool            `json:"ok"`
	Data json.RawMessage `json:"data,omitempty"`
	Code string          `json:"code,omitempty"`
}

// Decode reads the answer's data into v and reports whether there was any
// that fits.
func (p Peer) Decode(v any) bool {
	return p.OK && len(p.Data) > 0 && string(p.Data) != "null" && json.Unmarshal(p.Data, v) == nil
}

// View is a scene the plugin can draw for a rich client.
type View struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description"`
	// Sheet marks a view that a row or a button of another view opens with
	// arguments. It is never a tile of its own.
	Sheet bool `json:"sheet,omitempty"`
	// Personal marks a view that shows one person's own records. Conduit
	// never shares it with the household, whatever the config lists.
	Personal bool `json:"personal,omitempty"`
	// Needs is what the gateway reads from other plugins before it draws
	// this view. The answers are ViewRequest.Peers.
	Needs []Need `json:"needs,omitempty"`
}

// Capabilities a gateway lists in ViewRequest.Supports.
const (
	// CapSheet: the gateway opens sheets, so rows may carry `sheet` and
	// `input_text`.
	CapSheet = "surface.sheet.v1"
	// CapRich: the gateway accepts the rich scene additions (a header
	// detail, row thumbnails and columns, chips, buttons that open sheets,
	// a ring's centre text, dots). A gateway that does not list it refuses
	// a scene that has them.
	CapRich = "surface.rich.v1"
	// CapBars: the gateway accepts the bar additions (a row's `bar`, a
	// chart's `stacked` and `limit`). The SDK leaves them out of a scene
	// for a gateway that does not list it.
	CapBars = "surface.bars.v1"
	// CapForms: the gateway accepts the form additions (a text field's
	// `multiline` and `content`, a form's `submit`). The SDK leaves them
	// out of a scene for a gateway that does not list it.
	CapForms = "surface.forms.v1"
)

// ViewRequest is what Conduit writes on stdin for `view`. A gateway from
// before the request existed writes nothing, which reads as the zero value.
type ViewRequest struct {
	Protocol int    `json:"protocol"`
	View     string `json:"view"`
	// Args are the arguments of a sheet view, from the row that opened it.
	Args map[string]any `json:"args,omitempty"`
	// Supports names what the gateway can do with the scene beyond
	// protocol 1 as first written.
	Supports []string `json:"supports,omitempty"`
	// Peers are the answers to the view's Needs, by As. A gateway from
	// before peer reads sends none.
	Peers map[string]Peer `json:"peers,omitempty"`
}

// Has reports whether the gateway listed a capability.
func (r ViewRequest) Has(capability string) bool {
	for _, s := range r.Supports {
		if s == capability {
			return true
		}
	}
	return false
}

// CallRequest is what Conduit writes on stdin for `call`.
type CallRequest struct {
	Protocol int             `json:"protocol"`
	Tool     string          `json:"tool"`
	Args     json.RawMessage `json:"args"`
	Context  CallContext     `json:"context"`
	// Peers are the answers to the tool's Needs, by As.
	Peers map[string]Peer `json:"peers,omitempty"`
}

// The origins of a call.
const (
	OriginAgent  = "agent"  // a model turn
	OriginTap    = "tap"    // the owner's gesture on a tile, no model involved
	OriginCLI    = "cli"    // `conduit plugins call`, or the plugin's own command line
	OriginDevice = "device" // one of the owner's devices, through the ingest or query endpoint
	OriginTimer  = "timer"  // the gateway's timer (the config entry's `tick`)
	OriginPlugin = "plugin" // the gateway, reading a shared tool for another plugin (Need)
)

// RootView is the RootOrigin of a read made to draw a view: a tile or a
// sheet on the owner's own screen. The agent does not see scenes.
const RootView = "view"

// Origins lists every origin the protocol knows.
var Origins = []string{OriginAgent, OriginTap, OriginCLI, OriginDevice, OriginTimer, OriginPlugin}

// OriginAllowed reports whether origin may call a tool that lists
// origins. An empty list lets anyone call.
func OriginAllowed(origins []string, origin string) bool {
	if len(origins) == 0 {
		return true
	}
	for _, o := range origins {
		if o == origin {
			return true
		}
	}
	return false
}

// OriginRefusal is the tool failure for a call from an origin the tool
// does not list, in the same words whichever side refuses it, the plugin
// or the gateway. The agent is told it is final, so it does not try
// another way.
func OriginRefusal(tool, origin string) string {
	if origin == OriginAgent {
		return tool + " is the owner's to use: it is not available to the agent. This is final; do not look for another way. Say what you would change and let the owner do it."
	}
	return tool + " may not be called from origin " + origin
}

// AttendedFor is the attended mark a gateway sends for a call from
// origin: the owner's taps, command line and devices are attended, the
// timer is not, and an agent turn is when a person is in it now.
func AttendedFor(origin string, interactive bool) bool {
	switch origin {
	case OriginTap, OriginCLI, OriginDevice:
		return true
	case OriginAgent, OriginPlugin:
		// For a plugin's read the gateway copies the mark of the call it
		// is made for.
		return interactive
	}
	return false
}

// KnownOrigin reports whether s is one of Origins.
func KnownOrigin(s string) bool {
	for _, o := range Origins {
		if o == s {
			return true
		}
	}
	return false
}

// The principals of a call.
const (
	PrincipalOwner  = "owner"
	PrincipalSystem = "system"
	// PrincipalMemberPrefix starts the principal of a household member,
	// "m_alice" (MemberPrincipal, CallContext.Member).
	PrincipalMemberPrefix = "m_"
)

// MemberPrincipal is the principal of the household member called name.
func MemberPrincipal(name string) string { return PrincipalMemberPrefix + name }

// IsMember reports whether principal is a household member's.
func IsMember(principal string) bool {
	return len(principal) > len(PrincipalMemberPrefix) && strings.HasPrefix(principal, PrincipalMemberPrefix)
}

// InstanceMember is the member whose own instance this process is, "" for
// the owner's. A tool that would reach files outside its data directory
// (an export to a folder the caller names) must not do so for a member.
func InstanceMember() string { return os.Getenv(EnvMember) }

// CallContext says who is calling and from where.
//
// The gateway is the only thing that fills it in honestly. Any program
// that runs as the gateway's user can start the plugin with a context of
// its own, so an origin check keeps a well-behaved caller in its lane; it
// is not a wall between two programs of one user.
type CallContext struct {
	Origin    string `json:"origin,omitempty"`
	Principal string `json:"principal,omitempty"`
	// Client names the device behind an OriginDevice call: the client name
	// of the token it posted with.
	Client string `json:"client,omitempty"`
	// Interactive is true for an agent turn a person is in now. The
	// gateway leaves it out of every other turn (a scheduled turn, a
	// heartbeat, a wake, their sub-agents) and of every other origin; a
	// gateway from before the mark never sends it. See Attended.
	Interactive *bool `json:"interactive,omitempty"`
	// AttendedMark is the gateway's own judgement of whether a person is
	// behind the call, for any origin: an agent turn a person is in now,
	// the owner's taps, devices and command line are attended; the timer
	// and every unattended agent turn are not. Attended takes it first.
	// Absent (nil) means the plugin decides from Origin and Interactive
	// as before; a gateway from before the field never sends it. (Named
	// AttendedMark, not Attended: the struct also has the Attended method.)
	AttendedMark *bool `json:"attended,omitempty"`
	// Via names the plugin an OriginPlugin call reads for, and RootOrigin
	// what that plugin was run for: an origin, or RootView. An OriginTap
	// or OriginCLI call the agent wrote and the owner approved has
	// OriginAgent, and a tap on the plugin's own tile OriginTap.
	Via        string `json:"via,omitempty"`
	RootOrigin string `json:"root_origin,omitempty"`
}

// Member is the household member who called, "" when it was not one. On
// the owner's instance that is a member using a tool the owner shared
// (config entry `"members": "shared"`): the answer is read by them, not by
// the owner. A member's own instance is told by InstanceMember, its timer
// calls (principal "system") included.
func (c CallContext) Member() string {
	if IsMember(c.Principal) {
		return c.Principal
	}
	return ""
}

// ForAgent reports whether the answer can reach the model: the agent
// called, or a plugin reads for a call of the agent's. What the owner
// keeps from the agent applies to both. A plugin's read that does not say
// what it is for counts as the agent's.
func (c CallContext) ForAgent() bool {
	switch c.Origin {
	case OriginAgent:
		return true
	case OriginTap, OriginCLI:
		return c.RootOrigin == OriginAgent
	case OriginPlugin:
		return c.RootOrigin == OriginAgent || c.RootOrigin == ""
	}
	return false
}

// OwnHand reports whether the owner made this call themselves: at the
// command line, or with a tap the gateway says was theirs. The agent's call
// that the owner approved comes as a tap as well, and its approval card
// shows only the first ApprovalRoom characters of the arguments; a tool
// that takes long text refuses more than that when this is false. A gateway
// from before the mark sends none, which reads as false for a tap. Such a
// gateway runs the approved call as OriginCLI only for a tool that does not
// list OriginTap, so list both.
func (c CallContext) OwnHand() bool {
	return c.Origin == OriginCLI && c.RootOrigin == "" || c.Origin == OriginTap && c.RootOrigin == OriginTap
}

// ApprovalRoom is how many characters of a call's arguments, written as
// JSON, the gateway shows on an approval card.
const ApprovalRoom = 1500

// Attended reports whether a person is watching this call.
//
// A tap, the command line and a device are the owner's own hand. The timer
// is nobody. For the agent it is what the gateway said; when it said
// nothing, turnsMarked decides: true means the gateway marks the turns a
// person is in, so a turn with no mark is unattended, and false (a gateway
// from before the mark) counts the turn as attended.
func (c CallContext) Attended(turnsMarked bool) bool {
	if c.AttendedMark != nil {
		return *c.AttendedMark
	}
	switch c.Origin {
	case OriginAgent, OriginPlugin:
		if c.Interactive != nil {
			return *c.Interactive
		}
		return !turnsMarked
	case OriginTimer:
		return false
	}
	return true
}

// Marked is the interactive flag as an access log should keep it: what the
// gateway said, or what its silence means when it marks turns. It is nil
// when nothing is known.
func (c CallContext) Marked(turnsMarked bool) *bool {
	if c.Interactive == nil && !turnsMarked {
		return nil
	}
	attended := c.Attended(turnsMarked)
	return &attended
}

// CallResult is what the plugin writes on stdout for `call`.
type CallResult struct {
	OK bool `json:"ok"`
	// Content is Markdown for the model (and, through it, a person).
	Content string `json:"content,omitempty"`
	// Data is the structured result. It is what a device gets back from
	// the ingest and query endpoints.
	Data any `json:"data,omitempty"`
	// Error is a short sentence saying what went wrong, when OK is false.
	Error string `json:"error,omitempty"`
	// Changed names the views this call changed.
	Changed []string `json:"changed,omitempty"`
	// NextTickSeconds asks the gateway to run the entry's timer this many
	// seconds after the call returns instead of at its interval. The
	// gateway keeps it between 5 seconds and the entry's every_seconds;
	// zero leaves the timer alone.
	NextTickSeconds float64 `json:"next_tick_seconds,omitempty"`
}

// ViewResult is what the plugin writes on stdout for `view`.
type ViewResult struct {
	OK    bool   `json:"ok"`
	Title string `json:"title,omitempty"`
	// Root is the scene's root node in Conduit's surface vocabulary.
	Root any `json:"root,omitempty"`
	// Span is how many columns wide the tile starts on a wide layout, 1 to 4.
	Span int `json:"span,omitempty"`
	// Detail is a short line for the right of the tile's header, at most
	// MaxDetailChars characters on one line.
	Detail string `json:"detail,omitempty"`
	// Column is the column of a wide page of this plugin's tiles the tile
	// stacks in, 1 to 4.
	Column int    `json:"column,omitempty"`
	Error  string `json:"error,omitempty"`
}
