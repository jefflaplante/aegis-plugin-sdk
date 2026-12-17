// Package scene builds, downgrades and checks the scenes a plugin's views
// draw, in Conduit's surface vocabulary (Conduit's docs/rich-client.md and
// the tile sections of docs/plugins.md).
//
// A node is a plain map, so anything the vocabulary has can be written
// without waiting for a builder here: the builders cover what the plugins
// draw most, and With sets the rest.
package scene

import (
	"strings"
	"time"
	"unicode"
)

// Node is one node of a scene.
type Node = map[string]any

// With sets more properties on a node and returns it: With(Text("12", "mono"), "tone", "accent").
func With(n Node, kv ...any) Node {
	if n == nil {
		return nil
	}
	for i := 0; i+1 < len(kv); i += 2 {
		n[kv[i].(string)] = kv[i+1]
	}
	return n
}

// compact drops nil children, so a view can leave a part out inline.
func compact(children []Node) []Node {
	out := make([]Node, 0, len(children))
	for _, c := range children {
		if c != nil {
			out = append(out, c)
		}
	}
	return out
}

// VStack stacks children top to bottom. Nil children are left out.
func VStack(gap int, children ...Node) Node {
	return Node{"type": "stack", "axis": "v", "gap": gap, "children": compact(children)}
}

// HStack lays children out in a row, centred on its line.
func HStack(gap int, children ...Node) Node {
	return Node{"type": "stack", "axis": "h", "gap": gap, "align": "center", "children": compact(children)}
}

// Row lays children out in a row without centring them on its line: each
// keeps its own height from the top.
func Row(gap int, children ...Node) Node {
	return Node{"type": "stack", "axis": "h", "gap": gap, "children": compact(children)}
}

// Grid lays children out in columns. A home tile caps a grid at two
// columns; for a row of three or more small figures use Figures.
func Grid(columns int, children ...Node) Node {
	return Node{"type": "grid", "columns": columns, "gap": 12, "children": compact(children)}
}

// Wrap is a grid whose cells are at least minCell wide, so its children
// wrap on a narrow tile.
func Wrap(minCell, gap int, children ...Node) Node {
	return Node{"type": "grid", "min_cell": minCell, "gap": gap, "children": compact(children)}
}

// Divider is a thin rule.
func Divider() Node { return Node{"type": "divider"} }

// Text is text in a style: "body", "label", "caption", "mono", "display", "chip".
func Text(value, style string) Node {
	n := Node{"type": "text", "value": value}
	if style != "" {
		n["style"] = style
	}
	return n
}

// Label is a small heading over what follows.
func Label(value string) Node { return Text(value, "label") }

// Caption is the quiet last line of a tile: its "as of" time, a note. An
// empty caption is nil, which the stacks leave out.
func Caption(value string) Node {
	if value == "" {
		return nil
	}
	return With(Text(value, "caption"), "tone", "muted")
}

// Note is a view with nothing to draw but a sentence.
func Note(value string) Node { return With(Text(value, "body"), "tone", "muted") }

// Chip is a small boxed label in a tone. It is a rich addition: Plain
// turns it into a label.
func Chip(value, tone string) Node {
	return Node{"type": "text", "value": value, "style": "chip", "tone": tone}
}

// Icon is a symbol. size is "s", "m" or "l"; tone may be empty.
func Icon(name, size, tone string) Node {
	n := Node{"type": "icon", "name": name}
	if size != "" {
		n["size"] = size
	}
	if tone != "" {
		n["tone"] = tone
	}
	return n
}

// Metric is a named reading. unit and sub (a quiet line under it) may be
// empty.
func Metric(label, value, unit, sub string) Node {
	n := Node{"type": "metric", "label": label, "value": value, "size": "s"}
	if unit != "" {
		n["unit"] = unit
	}
	if sub != "" {
		n["delta"] = sub
	}
	return n
}

// Headline is a tile's one large figure with a few words under it.
func Headline(value, under string) Node {
	big := With(Text(value, "display"), "size", "l")
	if under == "" {
		return big
	}
	// Under the figure, not beside it: a row shares its width between its
	// children, which leaves the words floating and wraps a long figure.
	return VStack(2, big, With(Text(under, "body"), "tone", "muted"))
}

// Figures is a row of small figures, each a name over its value, sharing
// the tile's width.
func Figures(children ...Node) Node {
	return Node{"type": "stack", "axis": "h", "gap": 12, "children": compact(children)}
}

// Figure is one of them; unit and sub (a quiet line under the value) may
// be empty.
func Figure(name, value, unit, sub string) Node {
	if unit != "" {
		value += " " + unit
	}
	return VStack(2, With(Label(name), "tone", "muted"), With(Text(value, "mono"), "size", "l"), Caption(sub))
}

// Symbol gives a Figure or a Metric a symbol beside its name and draws
// both it and the value in a tone. A rich addition on a Metric: Plain
// leaves out a symbol an older gateway does not know.
func Symbol(fig Node, icon, tone string) Node {
	if fig["type"] == "metric" {
		fig["icon"] = icon
		if tone != "" {
			fig["tone"] = tone
		}
		return fig
	}
	kids, _ := fig["children"].([]Node)
	if len(kids) < 2 {
		return fig
	}
	kids[1]["tone"] = tone
	kids[0] = Node{"type": "stack", "axis": "h", "gap": 4, "align": "center",
		"children": []Node{Icon(icon, "s", tone), kids[0]}}
	return fig
}

// Spark is a small line of values with no axes.
func Spark(values []float64, tone string) Node {
	n := Node{"type": "spark", "values": values}
	if tone != "" {
		n["tone"] = tone
	}
	return n
}

// Series is one line, set of bars or set of dots of a Chart.
type Series struct {
	Name   string
	Values []float64
	Tone   string
	// Low and High make a range series.
	Low, High []float64
	// Kind draws this series its own way over the chart's ("dots"). A rich
	// addition.
	Kind string
}

// Chart is a chart of kind "line", "bar" or (a rich addition) "dots".
func Chart(kind string, xLabels []string, series ...Series) Node {
	out := make([]Node, 0, len(series))
	for _, s := range series {
		e := Node{"values": s.Values}
		if s.Name != "" {
			e["name"] = s.Name
		}
		if s.Tone != "" {
			e["tone"] = s.Tone
		}
		if s.Kind != "" {
			e["kind"] = s.Kind
		}
		if s.Low != nil {
			e["low"], e["high"] = s.Low, s.High
		}
		out = append(out, e)
	}
	n := Node{"type": "chart", "kind": kind, "series": out}
	if len(xLabels) > 0 {
		n["x_labels"] = xLabels
	}
	return n
}

// Image is a picture by address. The gateway fetches it; a plugin never
// names a file.
func Image(url, alt string) Node {
	return Node{"type": "image", "url": url, "alt": alt}
}

// Progress is a bar filled to value, 0 to 1.
func Progress(value float64) Node { return Node{"type": "progress", "value": value} }

// Playhead is a bar that moves by itself between redraws: where a track
// stood (positionMS of durationMS), whether it was playing, and when that
// was read. It is nil for a track with no length.
func Playhead(positionMS, durationMS int64, playing bool, asOf time.Time) Node {
	if durationMS <= 0 {
		return nil
	}
	if positionMS > durationMS {
		positionMS = durationMS
	}
	if positionMS < 0 {
		positionMS = 0
	}
	// Keep value: it is what a client that does not move the bar draws.
	n := Progress(float64(int(float64(positionMS)/float64(durationMS)*1000)) / 1000)
	n["playhead"] = Node{"position_ms": positionMS, "duration_ms": durationMS, "playing": playing,
		"as_of": asOf.UTC().Format("2006-01-02T15:04:05Z")}
	return n
}

// Call is the `plugin` handler of a button, a row action, a compose line
// or a slider: one of this plugin's tools and its arguments. Arguments are
// strings, numbers, booleans or nulls, at most 16.
func Call(tool string, args map[string]any) Node {
	if args == nil {
		args = map[string]any{}
	}
	return Node{"tool": tool, "args": args}
}

// Sheet is what a row or a button opens: a view the manifest marks as a
// sheet, with fixed arguments.
func Sheet(view string, args map[string]any) Node {
	n := Node{"view": view}
	if len(args) > 0 {
		n["args"] = args
	}
	return n
}

// Button calls one of this plugin's tools with fixed arguments. Set
// "confirm" with With to ask first.
func Button(id, label, tool string, args map[string]any) Node {
	return Node{"type": "action", "action_id": id, "label": label, "plugin": Call(tool, args)}
}

// RoundButton is an icon-only round button. The label is what assistive
// technology reads and what an older client shows.
func RoundButton(id, label, icon, tool string, args map[string]any) Node {
	return With(Button(id, label, tool, args), "icon", icon, "style", "round")
}

// SheetButton opens a sheet view. A rich addition: Plain turns a run of
// them into the rows of a list.
func SheetButton(id, label, view string, args map[string]any) Node {
	return Node{"type": "action", "action_id": id, "label": label, "sheet": Sheet(view, args)}
}

// Slider is a value the owner drags. The tool is called once, when they
// let go, with the argument whose value is exactly "{{input.value}}" set
// to the number.
func Slider(id, label string, value, min, max, step float64, tool string, args map[string]any) Node {
	return Node{"type": "slider", "id": id, "label": label, "value": value, "min": min, "max": max, "step": step,
		"plugin": Call(tool, args)}
}

// List is rows the owner reads and acts on. Every list of a scene needs
// its own id.
func List(id string, items ...Node) Node {
	return Node{"type": "list", "id": id, "items": compact(items)}
}

// Item is one row of a List.
func Item(id, title string) Node { return Node{"id": id, "title": title} }

// RowAction is a named action of a List's rows that calls one of this
// plugin's tools. Its arguments may use {{item.ref}}, {{item.id}} and
// {{op_id}}. effect is "remove" or "keep".
func RowAction(id, label, icon, tone, effect, tool string, args map[string]any) Node {
	n := Node{"id": id, "label": label, "icon": icon, "plugin": Call(tool, args)}
	if tone != "" {
		n["tone"] = tone
	}
	if effect != "" {
		n["effect"] = effect
	}
	return n
}

// Compose is a list's text field: what the owner types is given to the
// tool wherever an argument uses {{input.text}}.
func Compose(placeholder, tool string, args map[string]any) Node {
	return Node{"placeholder": placeholder, "plugin": Call(tool, args)}
}

// Slug makes a node id out of a name: lower-case letters and digits with
// dashes between, at most 40 characters.
func Slug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		s = "x"
	}
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	return s
}
