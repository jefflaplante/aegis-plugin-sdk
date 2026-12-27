package scene

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

// NodeTypes are the node types a plugin's tile may use: the gateway's
// built-in ones.
var NodeTypes = []string{"stack", "grid", "panel", "template", "spacer", "divider", "text", "markdown", "html",
	"image", "link", "metric", "forecast", "icon", "gauge", "progress", "spark", "chart", "rings", "spans",
	"status_list", "checklist", "timeline", "log", "table", "kv", "graph", "path", "action", "slider", "entity",
	"camera", "flapboard", "list"}

// Tones are the tones a node may be drawn in.
var Tones = []string{"neutral", "accent", "ok", "warn", "crit", "info", "muted"}

var (
	idRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.\-]{0,63}$`)
	refRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:@=\-]{0,199}$`)
	templateRe = regexp.MustCompile(`\{\{[^}]*\}\}`)
	formArgRe  = regexp.MustCompile(`^\{\{form\.([a-z][a-z0-9_]*)\}\}$`)
	fieldRe    = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	clockRe    = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
)

// Limits of a scene, from Conduit's docs/plugins.md.
const (
	MaxCallArgs     = 16
	MaxImages       = 24
	MaxLeadChars    = 16
	MaxValueChars   = 24
	MaxSliderID     = 58
	MaxOptions      = 8
	MaxFormFields   = 6
	MaxFormSubmit   = 24
	MaxEdgeActions  = 3
	MaxMenuActions  = 8
	MaxSliderStops  = 5
	maxPlayheadMS   = 24 * 60 * 60 * 1000
	composeTemplate = "{{input.text}}"
	sliderTemplate  = "{{input.value}}"
)

// Check applies the rules the gateway applies to a plugin's tile that a
// scene can break without a test of its own noticing, and returns what it
// found, each with the path of the node. It is a pre-flight, not the
// gateway's validator: a scene that passes may still be refused for a
// property this package does not know.
//
// m is the plugin's manifest, for checking that every button, row action
// and sheet names a tool or a sheet view the plugin declares and passes
// arguments the tool takes. With a nil manifest those checks are skipped.
//
// root may be built from Node values or decoded JSON.
func Check(root any, m *protocol.Manifest) []string {
	raw, err := json.Marshal(root)
	if err != nil {
		return []string{"root: " + err.Error()}
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return []string{"root: " + err.Error()}
	}
	c := &checker{ids: map[string]string{}}
	if m != nil {
		c.tools, c.views = map[string]protocol.Tool{}, map[string]protocol.View{}
		for _, t := range m.Tools {
			c.tools[t.Name] = t
		}
		for _, v := range m.Views {
			c.views[v.Name] = v
		}
	}
	c.node(tree, "root")
	if c.images > MaxImages {
		c.bad("root", "%d pictures, at most %d in a scene", c.images, MaxImages)
	}
	for id, path := range c.sliders {
		for _, suffix := range []string{".minus", ".plus"} {
			if other, ok := c.ids["action:"+id+suffix]; ok {
				c.bad(other, "action_id %s%s is taken by the slider at %s", id, suffix, path)
			}
		}
	}
	if c.lists > 1 {
		for _, path := range c.listsNoID {
			c.bad(path, "a scene with several lists needs an id on each")
		}
	}
	sort.Strings(c.problems)
	return c.problems
}

type checker struct {
	tools    map[string]protocol.Tool
	views    map[string]protocol.View
	problems []string
	// ids maps "<kind>:<id>" to the path that used it first.
	ids     map[string]string
	sliders map[string]string
	images  int
	// lists counts the scene's lists; listsNoID are the ones without an id.
	lists     int
	listsNoID []string
}

func (c *checker) bad(path, format string, a ...any) {
	c.problems = append(c.problems, path+": "+fmt.Sprintf(format, a...))
}

func (c *checker) unique(kind, id, path string) {
	key := kind + ":" + id
	if first, ok := c.ids[key]; ok {
		c.bad(path, "%s id %q is already used at %s", kind, id, first)
		return
	}
	c.ids[key] = path
}

func known(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func (c *checker) node(x any, path string) {
	n, ok := x.(map[string]any)
	if !ok {
		c.bad(path, "a node must be an object")
		return
	}
	typ := str(n, "type")
	if !known(NodeTypes, typ) {
		c.bad(path, "node type %q is not one a plugin's tile may use", typ)
		return
	}
	if tone, ok := n["tone"].(string); ok && !known(Tones, tone) {
		c.bad(path, "tone %q", tone)
	}
	if id, ok := n["id"].(string); ok && !idRe.MatchString(id) {
		c.bad(path, "id %q", id)
	}
	switch typ {
	case "text", "markdown":
		if str(n, "value") == "" {
			c.bad(path, "%s with no value", typ)
		}
	case "image":
		c.image(n, path)
	case "action":
		c.action(n, path)
	case "slider":
		c.slider(n, path)
	case "progress":
		if ph, ok := n["playhead"].(map[string]any); ok {
			c.playhead(ph, path)
		}
	case "list":
		c.list(n, path)
	case "flapboard":
		c.board(n, path)
	}
	if kids, ok := n["children"]; ok {
		list, isList := kids.([]any)
		if !isList {
			c.bad(path, "children must be a list")
		}
		for i, k := range list {
			c.node(k, fmt.Sprintf("%s.children[%d]", path, i))
		}
	}
}

func (c *checker) image(n map[string]any, path string) {
	c.images++
	if _, has := n["path"]; has {
		c.bad(path, "a plugin names a picture by url, never by path")
	}
	if str(n, "url") == "" {
		c.bad(path, "a picture needs a url")
	}
}

func (c *checker) action(n map[string]any, path string) {
	id := str(n, "action_id")
	if !idRe.MatchString(id) {
		c.bad(path, "action_id %q", id)
	} else {
		c.unique("action", id, path)
	}
	if str(n, "label") == "" {
		c.bad(path, "a button needs a label: it is what assistive technology reads")
	}
	if n["sheet"] != nil {
		for _, k := range []string{"plugin", "form", "confirm"} {
			if n[k] != nil {
				c.bad(path, "a button that opens a sheet takes no %s", k)
			}
		}
		c.sheet(n["sheet"], path+".sheet")
		return
	}
	if n["plugin"] != nil {
		fields := c.form(n["form"], path+".form")
		c.call(n["plugin"], path+".plugin", nil, fields, "")
	} else if n["form"] != nil {
		c.bad(path, "a form needs a plugin call to give its values to")
	}
}

func (c *checker) slider(n map[string]any, path string) {
	id := str(n, "id")
	if !idRe.MatchString(id) || len(id) > MaxSliderID {
		c.bad(path, "a slider needs an id of at most %d characters, got %q", MaxSliderID, id)
	} else {
		c.unique("slider", id, path)
		if c.sliders == nil {
			c.sliders = map[string]string{}
		}
		c.sliders[id] = path
	}
	num := func(key string, def float64) float64 {
		if v, ok := n[key].(float64); ok {
			return v
		}
		return def
	}
	min, max, step := num("min", 0), num("max", 100), num("step", 1)
	value, hasValue := n["value"].(float64)
	switch {
	case max <= min:
		c.bad(path, "max %v must be above min %v", max, min)
	case !hasValue || value < min || value > max:
		c.bad(path, "value %v must be between %v and %v", n["value"], min, max)
	}
	if step <= 0 {
		c.bad(path, "step %v must be above 0", step)
	}
	c.call(n["plugin"], path+".plugin", nil, nil, sliderTemplate)
}

func (c *checker) playhead(ph map[string]any, path string) {
	pos, okP := ph["position_ms"].(float64)
	dur, okD := ph["duration_ms"].(float64)
	if !okP || !okD || pos < 0 || dur <= 0 || pos > dur || dur > maxPlayheadMS || pos != float64(int64(pos)) || dur != float64(int64(dur)) {
		c.bad(path, "playhead %v of %v ms: whole numbers up to a day, the position within the duration", ph["position_ms"], ph["duration_ms"])
	}
	if _, ok := ph["playing"].(bool); !ok {
		c.bad(path, "playhead needs playing")
	}
	asOf := str(ph, "as_of")
	if t, err := time.Parse(time.RFC3339, asOf); err != nil || !strings.HasSuffix(asOf, "Z") || t.IsZero() {
		c.bad(path, "playhead as_of %q: use RFC 3339 in UTC", asOf)
	}
}

// sheet checks what a row or a button opens.
func (c *checker) sheet(raw any, path string) {
	s, ok := raw.(map[string]any)
	if !ok {
		c.bad(path, "sheet must be an object")
		return
	}
	view := str(s, "view")
	if c.views != nil {
		if v, ok := c.views[view]; !ok {
			c.bad(path, "opens %q, which is not a view", view)
		} else if !v.Sheet {
			c.bad(path, "opens %q, which the manifest does not mark as a sheet", view)
		}
	}
	args, _ := s["args"].(map[string]any)
	c.args(args, path)
	for k, v := range args {
		if sv, ok := v.(string); ok && templateRe.MatchString(sv) {
			c.bad(path, "argument %s: a sheet's arguments are fixed, no templates", k)
		}
	}
}

// args checks the shape every handler's arguments share.
func (c *checker) args(args map[string]any, path string) {
	if len(args) > MaxCallArgs {
		c.bad(path, "%d arguments, at most %d", len(args), MaxCallArgs)
	}
	for k, v := range args {
		switch v.(type) {
		case nil, string, float64, bool:
		default:
			c.bad(path, "argument %s must be a string, a number, a boolean or null", k)
		}
	}
}

// call checks a `plugin` handler. allowed are the templates its place
// takes; fields are the names of its form, each of which must be used as
// {{form.<name>}}; required is a template some argument must be exactly
// (or, for {{input.text}}, must contain).
func (c *checker) call(raw any, path string, allowed []string, fields map[string]bool, required string) {
	call, ok := raw.(map[string]any)
	if !ok {
		c.bad(path, "a plugin call must be an object with a tool")
		return
	}
	tool := str(call, "tool")
	var props map[string]any
	if c.tools != nil {
		t, ok := c.tools[tool]
		if !ok {
			c.bad(path, "calls %q, which is not a tool", tool)
		} else {
			props, _ = t.InputSchema["properties"].(map[string]any)
		}
	} else if !protocol.ValidToolName(tool) {
		c.bad(path, "tool %q", tool)
	}
	args, _ := call["args"].(map[string]any)
	c.args(args, path)
	used := map[string]bool{}
	gotRequired := required == ""
	for k, v := range args {
		if props != nil {
			if _, ok := props[k]; !ok {
				c.bad(path, "tool %s takes no argument %q", tool, k)
			}
		}
		s, isStr := v.(string)
		if !isStr {
			continue
		}
		if required == sliderTemplate {
			if s == sliderTemplate {
				gotRequired = true
				continue
			}
		} else if required != "" && strings.Contains(s, required) {
			gotRequired = true
		}
		for _, tpl := range templateRe.FindAllString(s, -1) {
			if f := formArgRe.FindStringSubmatch(tpl); f != nil && fields[f[1]] {
				// A field may be the whole argument or part of one
				// ("{{form.from}}-{{form.to}}"): the gateway fills in both.
				used[f[1]] = true
				continue
			}
			if !known(allowed, tpl) && tpl != required {
				c.bad(path, "argument %s uses %s, which this place does not fill in", k, tpl)
			}
		}
	}
	if !gotRequired {
		c.bad(path, "one argument must use %s", required)
	}
	for f := range fields {
		if !used[f] {
			c.bad(path, "the form's field %s is not used as {{form.%s}}", f, f)
		}
	}
}

// form checks an action's form and returns its field names.
func (c *checker) form(raw any, path string) map[string]bool {
	names := map[string]bool{}
	if raw == nil {
		return names
	}
	f, _ := raw.(map[string]any)
	fields, _ := f["fields"].([]any)
	if len(fields) == 0 || len(fields) > MaxFormFields {
		c.bad(path, "a form of %d fields, use 1 to %d", len(fields), MaxFormFields)
	}
	if submit, has := f["submit"]; has {
		if s, _ := submit.(string); s == "" || len([]rune(s)) > MaxFormSubmit {
			c.bad(path, "submit %v, use 1 to %d characters", submit, MaxFormSubmit)
		}
	}
	for _, x := range fields {
		field, _ := x.(map[string]any)
		name := str(field, "name")
		if !fieldRe.MatchString(name) || names[name] {
			c.bad(path, "field name %q is invalid or repeated", name)
			continue
		}
		names[name] = true
		if str(field, "label") == "" {
			c.bad(path, "field %s needs a label", name)
		}
		def, hasDef := field["default"].(string)
		opts, _ := field["options"].([]any)
		switch field["kind"] {
		case "time":
			if hasDef && !clockRe.MatchString(def) {
				c.bad(path, "field %s defaults to %q, use 24-hour HH:MM", name, def)
			}
		case "choice":
			found := !hasDef
			for _, o := range opts {
				opt, _ := o.(map[string]any)
				if str(opt, "value") == "" || str(opt, "label") == "" {
					c.bad(path, "field %s has an option without a value or a label", name)
				}
				found = found || str(opt, "value") == def
			}
			if len(opts) == 0 || len(opts) > MaxOptions {
				c.bad(path, "field %s has %d options, use 1 to %d", name, len(opts), MaxOptions)
			} else if !found {
				c.bad(path, "field %s defaults to %q, which is not one of its options", name, def)
			}
		case "text":
		default:
			c.bad(path, "field %s has kind %v, use time, choice or text", name, field["kind"])
		}
		if content := field["content"]; content != nil && content != "email" {
			c.bad(path, "field %s has content %v, use email", name, content)
		}
		if field["kind"] != "text" && (field["multiline"] != nil || field["content"] != nil) {
			c.bad(path, "field %s has multiline or content but is not a text", name)
		}
		if field["kind"] != "choice" && opts != nil {
			c.bad(path, "field %s has options but is not a choice", name)
		}
	}
	return names
}

func (c *checker) list(n map[string]any, path string) {
	c.lists++
	actions, _ := n["actions"].([]any)
	switch id := str(n, "id"); {
	case id != "":
		// The pattern was checked with every node's id.
		c.unique("list", id, path)
	case len(actions) > 0 || n["compose"] != nil:
		c.bad(path, "a list with actions or a compose line needs an id")
	default:
		c.listsNoID = append(c.listsNoID, path)
	}
	declared := map[string]bool{}
	for _, raw := range actions {
		a, _ := raw.(map[string]any)
		aid := str(a, "id")
		apath := path + ".actions." + aid
		if !idRe.MatchString(aid) || declared[aid] {
			c.bad(path, "action id %q is invalid or repeated", aid)
			continue
		}
		declared[aid] = true
		if str(a, "label") == "" {
			c.bad(apath, "a row action needs a label")
		}
		if tone, ok := a["tone"].(string); ok && !known(Tones, tone) {
			c.bad(apath, "tone %q", tone)
		}
		if _, ok := a["pending_icon"]; ok && a["effect"] != "keep" {
			c.bad(apath, "pending_icon needs effect keep")
		}
		if a["plugin"] == nil {
			// A local action (the client's own, such as undo) calls nothing.
			continue
		}
		allowed := []string{"{{item.ref}}", "{{item.id}}", "{{op_id}}"}
		required := ""
		if a["input"] != nil {
			required = composeTemplate
		}
		fields := c.form(a["form"], apath+".form")
		c.call(a["plugin"], apath+".plugin", allowed, fields, required)
		opts, hasOpts := a["options"].([]any)
		if hasOpts && (len(opts) == 0 || len(opts) > MaxOptions) {
			c.bad(apath, "%d options, use 1 to %d", len(opts), MaxOptions)
		}
		call, _ := a["plugin"].(map[string]any)
		for i, o := range opts {
			opt, _ := o.(map[string]any)
			if str(opt, "label") == "" {
				c.bad(apath, "option %d has no label", i)
			}
			if opt["args"] != nil {
				c.call(map[string]any{"tool": call["tool"], "args": opt["args"]}, fmt.Sprintf("%s.options[%d]", apath, i), allowed, nil, "")
			}
		}
	}
	names := func(owner map[string]any, key, where string, max int) {
		raw, ok := owner[key].([]any)
		if !ok {
			return
		}
		if len(raw) > max {
			c.bad(where, "%s names %d actions, at most %d", key, len(raw), max)
		}
		for _, x := range raw {
			if aid, _ := x.(string); !declared[aid] {
				c.bad(where, "%s names %q, which is not one of the list's actions", key, aid)
			}
		}
	}
	names(n, "leading", path, MaxEdgeActions)
	names(n, "trailing", path, MaxEdgeActions)
	names(n, "menu", path, MaxMenuActions)
	names(n, "slider", path, MaxSliderStops)
	if comp, ok := n["compose"].(map[string]any); ok {
		if str(comp, "placeholder") == "" {
			c.bad(path+".compose", "a compose line needs a placeholder")
		}
		c.call(comp["plugin"], path+".compose.plugin", []string{"{{op_id}}"}, nil, composeTemplate)
	}
	seen := map[string]bool{}
	items, _ := n["items"].([]any)
	for i, raw := range items {
		it, ok := raw.(map[string]any)
		ipath := fmt.Sprintf("%s.items[%d]", path, i)
		if !ok {
			c.bad(ipath, "an item must be an object")
			continue
		}
		iid := str(it, "id")
		if !idRe.MatchString(iid) || seen[iid] {
			c.bad(ipath, "item id %q is invalid or repeated", iid)
		}
		seen[iid] = true
		if str(it, "title") == "" {
			c.bad(ipath, "an item needs a title")
		}
		if ref, ok := it["ref"].(string); ok && !refRe.MatchString(ref) {
			c.bad(ipath, "ref %q", ref)
		}
		if tone, ok := it["tone"].(string); ok && !known(Tones, tone) {
			c.bad(ipath, "tone %q", tone)
		}
		for key, max := range map[string]int{"lead": MaxLeadChars, "value": MaxValueChars, "value_detail": MaxValueChars} {
			if utf8.RuneCountInString(str(it, key)) > max {
				c.bad(ipath, "%s is longer than %d characters", key, max)
			}
		}
		if img, ok := it["image"].(map[string]any); ok {
			c.image(img, ipath+".image")
		}
		if it["sheet"] != nil {
			c.sheet(it["sheet"], ipath+".sheet")
		}
		if tap, ok := it["tap"].(string); ok && !declared[tap] {
			c.bad(ipath, "tap names %q, which is not one of the list's actions", tap)
		}
		names(it, "leading", ipath, MaxEdgeActions)
		names(it, "trailing", ipath, MaxEdgeActions)
		names(it, "menu", ipath, MaxMenuActions)
	}
}

// board checks the calls of a split-flap board's compose actions. The
// board itself (its cells, its device) is the gateway's to check.
func (c *checker) board(n map[string]any, path string) {
	comp, ok := n["compose"].(map[string]any)
	if !ok {
		return
	}
	if !idRe.MatchString(str(n, "id")) {
		c.bad(path, "a board with compose needs an id")
	}
	acts, _ := comp["actions"].([]any)
	if len(acts) < 1 || len(acts) > 4 {
		c.bad(path+".compose", "%d actions, use 1 to 4", len(acts))
	}
	seen := map[string]bool{}
	for _, raw := range acts {
		a, _ := raw.(map[string]any)
		aid := str(a, "id")
		apath := path + ".compose.actions." + aid
		if !idRe.MatchString(aid) || seen[aid] || str(a, "label") == "" {
			c.bad(apath, "a compose action needs a label and an id of its own")
		}
		seen[aid] = true
		fields := c.form(a["form"], apath+".form")
		c.call(a["plugin"], apath+".plugin", []string{"{{input.text}}", "{{input.align}}", "{{op_id}}"}, fields, "")
	}
}
