// Package plugintest helps a plugin test itself: a stand-in for the
// gateway that runs the built binary the way Conduit does, checks for
// scenes, and golden files.
package plugintest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
	"github.com/jefflaplante/aegis-plugin-sdk/scene"
)

// passEnv are the gateway's variables a plugin inherits. Everything else
// stays in the gateway.
var passEnv = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "TZ", "TMPDIR"}

// memberPassEnv is passEnv for a member's own instance.
var memberPassEnv = []string{"PATH", "LANG", "LC_ALL", "TZ"}

// Gateway runs a plugin's executable the way a Conduit gateway does: no
// shell, the small environment, the request on stdin, a timeout, bounded
// output, and the checks the gateway makes on what comes back. It makes no
// HTTP endpoint, keeps no tiles and applies no tool policy.
type Gateway struct {
	// Path is the plugin's executable.
	Path string
	// Name is the plugin's name in the config entry.
	Name string
	// Args are placed before the protocol verb. Nil is ["conduit"].
	Args []string
	// Env is the entry's `env`.
	Env map[string]string
	// DataDir is the plugin's private directory, for an entry with
	// "private_data": true. Empty leaves CONDUIT_PLUGIN_DATA unset.
	DataDir string
	// Member makes this the own instance of a household member,
	// "m_alice" (config entry `"members": "own"`): calls carry that
	// principal, and the plugin gets the small environment of such an
	// instance, with HOME and the working directory at DataDir, which it
	// needs. Env is then the entry's `member_env`.
	Member string
	// Dir is the working directory. Empty is the executable's directory.
	Dir string
	// Timeout bounds one call. Zero is the gateway's default, 30 seconds.
	Timeout time.Duration
	// Legacy makes the gateway one from before view requests and the
	// scene capabilities: a view gets an empty stdin.
	Legacy bool
	// Supports is what the gateway lists in a view request. Nil is both
	// capabilities of a current gateway.
	Supports []string
	// Unmarked makes the gateway one from before manifest origins and the
	// attended mark: it runs a call whatever origins the tool lists, and
	// sends no attended mark. A current gateway refuses a call from an
	// origin the tool does not list without running the plugin, and sends
	// protocol.AttendedFor unless the context already carries a mark.
	Unmarked bool
	// Peers answers the needs of the plugin's tools and views, by the
	// need's `as`. Only a declared need is answered; one with no entry
	// here comes back not_allowed, as without the owner's consent.
	Peers map[string]protocol.Peer

	manifest *protocol.Manifest
}

// Error is a protocol failure: the plugin could not be run, timed out,
// exited non-zero or printed something that is not the protocol.
type Error struct {
	Plugin, Verb, Msg string
	// Stderr is the end of what the plugin wrote to stderr.
	Stderr string
}

func (e *Error) Error() string {
	s := fmt.Sprintf("plugin %s %s: %s", e.Plugin, e.Verb, e.Msg)
	if e.Stderr != "" {
		s += ": " + e.Stderr
	}
	return s
}

// CallResult is a call's answer as the gateway keeps it.
type CallResult struct {
	OK              bool            `json:"ok"`
	Content         string          `json:"content,omitempty"`
	Data            json.RawMessage `json:"data,omitempty"`
	Error           string          `json:"error,omitempty"`
	Changed         []string        `json:"changed,omitempty"`
	NextTickSeconds float64         `json:"next_tick_seconds,omitempty"`
}

// startHome is HOME as the test binary started, before a test moved it.
var startHome = os.Getenv("HOME")

// Build compiles a main package into a temporary directory and returns the
// executable, with the mode the gateway insists on.
//
// Go's module and build caches stay where they were when the tests
// started, even when a test has pointed HOME at a temporary directory
// first: go would fill a cache there whose read-only files that test's
// cleanup cannot remove.
func Build(t testing.TB, pkg string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "plugin")
	cmd := exec.Command("go", "build", "-o", bin, pkg)
	cmd.Env = append(os.Environ(), goCaches(t)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, out)
	}
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// goCaches names Go's caches as they are under the starting HOME, for a
// test that has moved HOME. It is empty when HOME has not moved.
func goCaches(t testing.TB) []string {
	t.Helper()
	if startHome == "" || os.Getenv("HOME") == startHome {
		return nil
	}
	cmd := exec.Command("go", "env", "GOPATH", "GOMODCACHE", "GOCACHE")
	cmd.Env = append(os.Environ(), "HOME="+startHome)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go env: %v", err)
	}
	vals := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(vals) != 3 {
		t.Fatalf("go env: unexpected answer %q", out)
	}
	return []string{"GOPATH=" + vals[0], "GOMODCACHE=" + vals[1], "GOCACHE=" + vals[2]}
}

func (g *Gateway) fail(verb, msg string, stderr []byte) *Error {
	return &Error{Plugin: g.Name, Verb: verb, Msg: msg, Stderr: tail(string(stderr), 500)}
}

// tail returns the last n characters of s on one line.
func tail(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return "…" + string(r[len(r)-n:])
	}
	return s
}

func checkExecutable(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not executable", path)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s may be written by group or others (mode %04o); run chmod go-w on it", path, fi.Mode().Perm())
	}
	return nil
}

func (g *Gateway) env() []string {
	var out []string
	pass := passEnv
	if g.Member != "" {
		pass = memberPassEnv
	}
	for _, k := range pass {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	for k, v := range g.Env {
		out = append(out, k+"="+v)
	}
	if g.DataDir != "" {
		out = append(out, protocol.EnvDataDir+"="+g.DataDir)
	}
	if g.Member != "" {
		out = append(out, protocol.EnvMember+"="+g.Member, "HOME="+g.DataDir, "TMPDIR="+os.TempDir())
	}
	return append(out, protocol.EnvPlugin+"="+g.Name,
		fmt.Sprintf("%s=%d", protocol.EnvProtocol, protocol.Version), "CONDUIT_TOOL_SHELL=1")
}

// run executes <path> <args...> <verb...> and returns the plugin's stdout.
func (g *Gateway) run(timeout time.Duration, stdin []byte, limit int, verb ...string) ([]byte, error) {
	if err := checkExecutable(g.Path); err != nil {
		return nil, g.fail(verb[0], err.Error(), nil)
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	args := g.Args
	if args == nil {
		args = []string{"conduit"}
	}
	cmd := exec.CommandContext(ctx, g.Path, append(append([]string{}, args...), verb...)...)
	cmd.Dir = g.Dir
	if cmd.Dir == "" {
		cmd.Dir = filepath.Dir(g.Path)
	}
	if g.Member != "" {
		if g.DataDir == "" {
			return nil, g.fail(verb[0], "a member's instance needs DataDir", nil)
		}
		cmd.Dir = g.DataDir
	}
	cmd.Env = g.env()
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, g.fail(verb[0], fmt.Sprintf("timed out after %s", timeout), stderr.Bytes())
	case err != nil:
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, g.fail(verb[0], fmt.Sprintf("exited with status %d", ee.ExitCode()), stderr.Bytes())
		}
		return nil, g.fail(verb[0], err.Error(), stderr.Bytes())
	}
	if stdout.Len() > limit {
		return nil, g.fail(verb[0], fmt.Sprintf("printed more than %d bytes", limit), stderr.Bytes())
	}
	return stdout.Bytes(), nil
}

// Manifest loads the plugin's manifest and checks it as the gateway does
// at start. It is read once.
func (g *Gateway) Manifest() (*protocol.Manifest, error) {
	if g.manifest != nil {
		return g.manifest, nil
	}
	out, err := g.run(10*time.Second, nil, protocol.MaxManifestBytes, "manifest")
	if err != nil {
		return nil, err
	}
	m, err := protocol.ParseManifest(g.Name, out)
	if err != nil {
		return nil, g.fail("manifest", err.Error(), nil)
	}
	g.manifest = m
	return m, nil
}

// Version asserts the plugin reports want, failing the test with a diff
// when it does not. A build from a stale directory answers with the old
// version, and everything that passes afterwards is about the wrong
// binary — assert before asserting anything else.
func (g *Gateway) Version(t testing.TB, want string) {
	t.Helper()
	m, err := g.Manifest()
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if m.Version != want {
		t.Fatalf("plugin version is %q, want %q — rebuild and install before testing", m.Version, want)
	}
}

// Call runs one of the plugin's tools with the context a gateway would
// give it. A tool failure is a result with OK false; an error is a
// protocol failure (*Error).
func (g *Gateway) Call(tool string, args map[string]any, cc protocol.CallContext) (*CallResult, error) {
	return g.call(tool, args, cc, protocol.MaxResultBytes, 0)
}

// person is the principal of a call by hand or by the agent.
func (g *Gateway) person() string {
	if g.Member != "" {
		return g.Member
	}
	return protocol.PrincipalOwner
}

// ByMember is Call from a model turn of the household member called name,
// who is in it: on the owner's instance, a tool shared with members.
func (g *Gateway) ByMember(name, tool string, args map[string]any) (*CallResult, error) {
	yes := true
	return g.Call(tool, args, protocol.CallContext{Origin: protocol.OriginAgent, Principal: protocol.MemberPrincipal(name), Interactive: &yes})
}

// Agent is Call from a model turn; interactive says a person is in it.
func (g *Gateway) Agent(tool string, args map[string]any, interactive bool) (*CallResult, error) {
	cc := protocol.CallContext{Origin: protocol.OriginAgent, Principal: g.person()}
	if interactive {
		cc.Interactive = &interactive
	}
	return g.Call(tool, args, cc)
}

// Tap is Call from the owner's gesture on a tile.
func (g *Gateway) Tap(tool string, args map[string]any) (*CallResult, error) {
	return g.Call(tool, args, protocol.CallContext{Origin: protocol.OriginTap, Principal: g.person()})
}

// Tick is the timer's call: no arguments, origin timer, principal system.
func (g *Gateway) Tick(tool string) (*CallResult, error) {
	return g.Call(tool, nil, protocol.CallContext{Origin: protocol.OriginTimer, Principal: protocol.PrincipalSystem})
}

// Ingest is a body one of the owner's devices posted to the ingest
// endpoint: the body is the tool's arguments, the answer's `data` what the
// device gets back, with the endpoint's larger bound.
func (g *Gateway) Ingest(tool string, body map[string]any, client string) (*CallResult, error) {
	cc := protocol.CallContext{Origin: protocol.OriginDevice, Principal: g.person(), Client: client}
	return g.call(tool, body, cc, protocol.MaxIngestDataBytes+protocol.IngestEnvelopeBytes, protocol.MaxIngestDataBytes)
}

// Query is a question a device posted to the query endpoint. The gateway
// only lets a read tool answer one.
func (g *Gateway) Query(tool string, body map[string]any, client string) (*CallResult, error) {
	m, err := g.Manifest()
	if err != nil {
		return nil, err
	}
	for _, t := range m.Tools {
		if t.Name == tool && t.Effect != protocol.EffectRead {
			return nil, g.fail("call", "query names the write tool "+tool, nil)
		}
	}
	cc := protocol.CallContext{Origin: protocol.OriginDevice, Principal: g.person(), Client: client}
	return g.Call(tool, body, cc)
}

func (g *Gateway) call(tool string, args map[string]any, cc protocol.CallContext, limit, maxData int) (*CallResult, error) {
	m, err := g.Manifest()
	if err != nil {
		return nil, err
	}
	if !g.Unmarked {
		for _, mt := range m.Tools {
			if mt.Name == tool && !protocol.OriginAllowed(mt.Origins, cc.Origin) {
				return &CallResult{OK: false, Error: protocol.OriginRefusal(tool, cc.Origin)}, nil
			}
		}
		if cc.AttendedMark == nil {
			attended := protocol.AttendedFor(cc.Origin, cc.Interactive != nil && *cc.Interactive)
			cc.AttendedMark = &attended
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	body := map[string]any{"protocol": protocol.Version, "tool": tool, "args": args, "context": cc}
	for _, mt := range m.Tools {
		// A peer's own needs are never read: peers are not chained.
		if mt.Name == tool && cc.Origin != protocol.OriginPlugin && len(mt.Needs) > 0 {
			body["peers"] = g.peers(mt.Needs)
		}
	}
	req, err := json.Marshal(body)
	if err != nil {
		return nil, g.fail("call", "arguments cannot be encoded: "+err.Error(), nil)
	}
	out, err := g.run(g.Timeout, req, limit, "call", tool)
	if err != nil {
		return nil, err
	}
	var res CallResult
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, g.fail("call", "result is not valid JSON: "+err.Error(), nil)
	}
	if maxData > 0 && len(res.Data) > maxData {
		return nil, g.fail("call", fmt.Sprintf("data is more than %d bytes", maxData), nil)
	}
	if !res.OK && strings.TrimSpace(res.Error) == "" {
		res.Error = "the plugin reported a failure without a reason"
	}
	if r := []rune(res.Error); len(r) > protocol.MaxErrorChars {
		res.Error = string(r[:protocol.MaxErrorChars])
	}
	// Only views the manifest declares count as changed.
	var views []string
	for _, v := range res.Changed {
		for _, mv := range m.Views {
			if mv.Name == v && !contains(views, v) {
				views = append(views, v)
			}
		}
	}
	res.Changed = views
	return &res, nil
}

func (g *Gateway) peers(needs []protocol.Need) map[string]protocol.Peer {
	if len(needs) == 0 {
		return nil
	}
	out := make(map[string]protocol.Peer, len(needs))
	for _, n := range needs {
		p, ok := g.Peers[n.As]
		if !ok {
			p = protocol.Peer{Code: protocol.PeerNotAllowed}
		}
		out[n.As] = p
	}
	return out
}

// Shared is Call as the gateway makes it for another plugin (via), itself
// run for root: an origin, or protocol.RootView. A tool that is not shared
// is refused.
func (g *Gateway) Shared(tool string, args map[string]any, via, root string) (*CallResult, error) {
	m, err := g.Manifest()
	if err != nil {
		return nil, err
	}
	for _, t := range m.Tools {
		if t.Name == tool && !t.Share {
			return nil, g.fail("call", tool+" is not shared", nil)
		}
	}
	return g.Call(tool, args, protocol.CallContext{Origin: protocol.OriginPlugin, Principal: g.person(), Via: via, RootOrigin: root})
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// View draws one of the plugin's views. args are a sheet's arguments, nil
// for a tile. A view the manifest does not declare, an answer the protocol
// bounds refuse and a scene that fails scene.Check are errors: the gateway
// would draw a note saying why in the tile's place.
func (g *Gateway) View(name string, args map[string]any) (*protocol.ViewResult, error) {
	m, err := g.Manifest()
	if err != nil {
		return nil, err
	}
	declared := false
	var needs []protocol.Need
	for _, v := range m.Views {
		if v.Name == name {
			declared, needs = true, v.Needs
		}
	}
	if !declared {
		return nil, g.fail("view", "the manifest declares no view "+name, nil)
	}
	var stdin []byte
	if !g.Legacy {
		supports := g.Supports
		if supports == nil {
			supports = []string{protocol.CapSheet, protocol.CapRich}
		}
		stdin, err = json.Marshal(protocol.ViewRequest{Protocol: protocol.Version, View: name, Args: args, Supports: supports, Peers: g.peers(needs)})
		if err != nil {
			return nil, g.fail("view", "arguments are not JSON: "+err.Error(), nil)
		}
	}
	out, err := g.run(g.Timeout, stdin, protocol.MaxResultBytes, "view", name)
	if err != nil {
		return nil, err
	}
	var res protocol.ViewResult
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, g.fail("view", "result is not valid JSON: "+err.Error(), nil)
	}
	if !res.OK {
		return &res, nil
	}
	if err := res.Validate(); err != nil {
		return nil, g.fail("view", err.Error(), nil)
	}
	if problems := scene.Check(res.Root, m); len(problems) > 0 {
		return nil, g.fail("view", "the scene does not validate: "+strings.Join(problems, "; "), nil)
	}
	return &res, nil
}
