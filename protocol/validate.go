package protocol

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The checks below are the gateway's own (its internal/plugins/protocol.go
// and internal/config/plugins.go), so that a manifest or a view answer the
// gateway would refuse fails in the plugin's tests first.

var (
	pluginNameRe = regexp.MustCompile(`^[a-z][a-z0-9]{0,23}$`)
	toolNameRe   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

// ValidPluginName reports whether s can be a plugin's name: 1 to 24
// lower-case letters and digits, starting with a letter.
func ValidPluginName(s string) bool { return pluginNameRe.MatchString(s) }

// ValidToolName reports whether s can name a tool or a view.
func ValidToolName(s string) bool { return toolNameRe.MatchString(s) }

// ParseManifest decodes a manifest and checks it for the plugin the
// gateway's config calls name.
func ParseManifest(name string, data []byte) (*Manifest, error) {
	if len(data) > MaxManifestBytes {
		return nil, fmt.Errorf("manifest is larger than %d bytes", MaxManifestBytes)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("manifest is not valid JSON: %w", err)
	}
	if err := m.Validate(name); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks a manifest against the protocol's rules. name is the
// plugin's name in the gateway's config; empty checks the manifest's own
// name instead.
func (m *Manifest) Validate(name string) error {
	if m.Protocol != Version {
		return fmt.Errorf("manifest protocol %d is not supported (the gateway speaks %d)", m.Protocol, Version)
	}
	if name == "" {
		if !ValidPluginName(m.Name) {
			return fmt.Errorf("manifest name %q: use 1 to 24 lower-case letters and digits, starting with a letter", m.Name)
		}
	} else if m.Name != name {
		return fmt.Errorf("manifest names the plugin %q, the config %q", m.Name, name)
	}
	if err := checkText("description", m.Description, MaxDescriptionChars, false); err != nil {
		return err
	}
	if err := checkText("guide", m.Guide, MaxGuideChars, true); err != nil {
		return err
	}
	if err := checkText("version", m.Version, 64, true); err != nil {
		return err
	}
	if len(m.Tools) == 0 || len(m.Tools) > MaxTools {
		return fmt.Errorf("manifest must declare 1 to %d tools", MaxTools)
	}
	if len(m.Views) > MaxViews {
		return fmt.Errorf("manifest declares more than %d views", MaxViews)
	}
	views := map[string]bool{}
	for _, v := range m.Views {
		if !ValidToolName(v.Name) || views[v.Name] {
			return fmt.Errorf("view %q: invalid or repeated name", v.Name)
		}
		views[v.Name] = true
		if err := checkText("view "+v.Name+" description", v.Description, MaxDescriptionChars, false); err != nil {
			return err
		}
		if err := checkText("view "+v.Name+" title", v.Title, 80, true); err != nil {
			return err
		}
		if err := checkNeeds(m.Name, v.Needs); err != nil {
			return fmt.Errorf("view %s: %w", v.Name, err)
		}
	}
	tools := map[string]bool{}
	for _, t := range m.Tools {
		if !ValidToolName(t.Name) || tools[t.Name] {
			return fmt.Errorf("tool %q: invalid or repeated name", t.Name)
		}
		tools[t.Name] = true
		if err := checkText("tool "+t.Name+" description", t.Description, MaxDescriptionChars, false); err != nil {
			return err
		}
		if t.Effect != EffectRead && t.Effect != EffectWrite {
			return fmt.Errorf("tool %s: effect must be read or write", t.Name)
		}
		if err := checkSchema(t.InputSchema); err != nil {
			return fmt.Errorf("tool %s: input_schema %w", t.Name, err)
		}
		for _, c := range t.Changes {
			if !views[c] {
				return fmt.Errorf("tool %s: changes names unknown view %q", t.Name, c)
			}
		}
		for _, o := range t.Origins {
			if !KnownOrigin(o) {
				return fmt.Errorf("tool %s: origins names unknown origin %q", t.Name, o)
			}
		}
		if t.Share && t.Effect != EffectRead {
			return fmt.Errorf("tool %s: only a read tool may be shared", t.Name)
		}
		if t.Share && !OriginAllowed(t.Origins, OriginPlugin) {
			return fmt.Errorf("tool %s: a shared tool's origins must include %q", t.Name, OriginPlugin)
		}
		if err := checkNeeds(m.Name, t.Needs); err != nil {
			return fmt.Errorf("tool %s: %w", t.Name, err)
		}
	}
	return m.checkSignIn()
}

// checkSignIn checks the tool Manifest.SignIn names: one that nobody but a
// person's own command can reach.
func (m *Manifest) checkSignIn() error {
	if m.SignIn == "" {
		return nil
	}
	for _, t := range m.Tools {
		if t.Name != m.SignIn {
			continue
		}
		if t.Effect != EffectWrite || len(t.Origins) != 1 || t.Origins[0] != OriginCLI || t.Share {
			return fmt.Errorf("sign_in: %s must be a write tool with the one origin %q", t.Name, OriginCLI)
		}
		return nil
	}
	return fmt.Errorf("sign_in names unknown tool %q", m.SignIn)
}

// needArgRe is a whole-value template of a need's argument.
var needArgRe = regexp.MustCompile(`^\{\{args\.([a-z][a-z0-9_]{0,31})\}\}$`)

// checkNeeds checks what a tool or a view asks of other plugins.
func checkNeeds(self string, needs []Need) error {
	if len(needs) > MaxNeeds {
		return fmt.Errorf("needs more than %d reads", MaxNeeds)
	}
	seen := map[string]bool{}
	for _, n := range needs {
		if !ValidToolName(n.As) || seen[n.As] {
			return fmt.Errorf("need %q: invalid or repeated name", n.As)
		}
		seen[n.As] = true
		if !ValidPluginName(n.Plugin) || !ValidToolName(n.Tool) {
			return fmt.Errorf("need %s: %q is not a plugin's tool", n.As, n.Plugin+"."+n.Tool)
		}
		if n.Plugin == self {
			return fmt.Errorf("need %s: reads the plugin itself", n.As)
		}
		for k, v := range n.Args {
			if err := checkNeedArg(v, true); err != nil {
				return fmt.Errorf("need %s: argument %s: %w", n.As, k, err)
			}
		}
		b, err := json.Marshal(n.Args)
		if err != nil {
			return err
		}
		if len(b) > MaxSchemaBytes {
			return fmt.Errorf("need %s: args are larger than %d bytes", n.As, MaxSchemaBytes)
		}
	}
	return nil
}

// checkNeedArg refuses a template that would not be filled in: one that is
// not the whole value of an argument.
func checkNeedArg(v any, top bool) error {
	switch v := v.(type) {
	case string:
		if strings.Contains(v, "{{") && (!top || !needArgRe.MatchString(v)) {
			return fmt.Errorf("%q: a template is the whole value of an argument, {{args.<name>}}", v)
		}
	case []any:
		for _, x := range v {
			if err := checkNeedArg(x, false); err != nil {
				return err
			}
		}
	case []string:
		for _, x := range v {
			if err := checkNeedArg(x, false); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, x := range v {
			if err := checkNeedArg(x, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// FillNeedArgs is a need's arguments with the caller's put in their
// templates, as the gateway does it.
func FillNeedArgs(n Need, args map[string]any) map[string]any {
	out := make(map[string]any, len(n.Args))
	for k, v := range n.Args {
		if s, ok := v.(string); ok {
			if m := needArgRe.FindStringSubmatch(s); m != nil {
				if got, ok := args[m[1]]; ok {
					out[k] = got
				}
				continue
			}
		}
		out[k] = v
	}
	return out
}

func checkSchema(s map[string]any) error {
	if s == nil {
		return fmt.Errorf("is missing")
	}
	if s["type"] != "object" {
		return fmt.Errorf(`must have "type": "object"`)
	}
	if p, ok := s["properties"]; ok {
		if _, ok := p.(map[string]any); !ok {
			return fmt.Errorf("properties must be an object")
		}
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(b) > MaxSchemaBytes {
		return fmt.Errorf("is larger than %d bytes", MaxSchemaBytes)
	}
	return nil
}

// checkText bounds a manifest string and refuses control characters other
// than newlines and tabs: the text reaches the model's prompt.
func checkText(what, s string, max int, optional bool) error {
	if strings.TrimSpace(s) == "" {
		if optional {
			return nil
		}
		return fmt.Errorf("%s is required", what)
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("%s is not valid UTF-8", what)
	}
	if utf8.RuneCountInString(s) > max {
		return fmt.Errorf("%s is longer than %d characters", what, max)
	}
	for _, r := range s {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return fmt.Errorf("%s contains control characters", what)
		}
	}
	return nil
}

// Validate checks the parts of a view's answer the protocol bounds: the
// span, the column and the header detail. The scene itself is checked by
// the scene package.
func (r *ViewResult) Validate() error {
	if !r.OK {
		if strings.TrimSpace(r.Error) == "" {
			return fmt.Errorf("a view that fails must say why in error")
		}
		return nil
	}
	if r.Root == nil {
		return fmt.Errorf("a view that succeeds must have a root")
	}
	if r.Span < 0 || r.Span > 4 {
		return fmt.Errorf("span %d: use 1 to 4", r.Span)
	}
	if r.Column < 0 || r.Column > 4 {
		return fmt.Errorf("column %d: use 1 to 4", r.Column)
	}
	if utf8.RuneCountInString(r.Detail) > MaxDetailChars {
		return fmt.Errorf("detail is longer than %d characters", MaxDetailChars)
	}
	if strings.ContainsAny(r.Detail, "\r\n") {
		return fmt.Errorf("detail must be one line")
	}
	return nil
}
