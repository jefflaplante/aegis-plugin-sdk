package scene

import "encoding/json"

// RichIcons are the symbols only a gateway with the rich additions knows
// (protocol.CapRich).
var RichIcons = []string{"flame", "fork", "drop", "cup", "pill", "scale", "target", "calendar",
	"dumbbell", "trophy", "timer", "chart-up", "bolt", "leaf"}

// ActionIcons are the symbols of buttons. As an `icon` node, or the `icon`
// of a metric, they are a rich addition too: an older gateway knows them
// only on a button and a list row.
var ActionIcons = []string{"play", "pause", "stop", "next", "previous", "heart", "heart-fill", "playlist-add",
	"speaker", "speaker-mute", "shuffle", "move", "group", "plus", "minus"}

func actionIcon(name string) bool {
	for _, n := range ActionIcons {
		if n == name {
			return true
		}
	}
	return false
}

// plainIcon is what a row shows where an older gateway has no such symbol.
var plainIcon = map[string]string{"pill": "bujo-task", "trophy": "star", "fork": "clock"}

func richIcon(name string) bool {
	for _, n := range RichIcons {
		if n == name {
			return true
		}
	}
	return false
}

// Plain rewrites a scene into what a gateway from before the rich
// additions accepts. A view draws the scene in full, once, and Plain is
// applied when the gateway did not list protocol.CapRich. Nothing is lost
// but the layout:
//
//   - a row's lead becomes its meta, its value its badge (or both join the
//     subtitle when those are taken), and its thumbnail is left out;
//   - a chip becomes a label, a ring's centre its label;
//   - a chart loses dots, per-series kinds, the highlight and the axis and
//     legend switches; a progress bar its tone;
//   - a symbol the older gateway does not know is left out, or replaced on
//     a row by one it knows;
//   - a run of buttons that open sheets becomes the rows of a list when
//     sheets is true (the gateway listed protocol.CapSheet), and is left
//     out otherwise;
//   - without sheets, a row loses what would open one (`sheet`,
//     `input_text`): a gateway from before sheets refuses them.
//
// The result is a tree of map[string]any and []any, whatever the input's
// Go types were. The header detail is not part of the scene: clear it on
// the view's answer as well.
func Plain(root any, sheets bool) (any, error) {
	raw, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	plainNode(out, sheets)
	return out, nil
}

func plainNode(x any, sheets bool) {
	n, ok := x.(map[string]any)
	if !ok {
		return
	}
	if kids, ok := n["children"].([]any); ok {
		n["children"] = plainChildren(kids, sheets)
	}
	if name, _ := n["icon"].(string); n["type"] == "metric" && (richIcon(name) || actionIcon(name)) {
		delete(n, "icon")
	}
	switch n["type"] {
	case "list":
		items, _ := n["items"].([]any)
		for _, it := range items {
			if row, ok := it.(map[string]any); ok {
				plainRow(row)
				if !sheets {
					delete(row, "sheet")
					delete(row, "input_text")
				}
			}
		}
	case "gauge":
		if c, ok := n["center"].(map[string]any); ok {
			if _, has := n["label"]; !has {
				value, _ := c["value"].(string)
				label, _ := c["label"].(string)
				n["label"] = join(value, " ", label)
			}
		}
		delete(n, "center")
	case "chart":
		delete(n, "highlight")
		delete(n, "legend")
		delete(n, "axis")
		if n["kind"] == "dots" {
			n["kind"] = "line"
		}
		series, _ := n["series"].([]any)
		for _, s := range series {
			if m, ok := s.(map[string]any); ok {
				delete(m, "kind")
			}
		}
	case "progress":
		delete(n, "tone")
	case "text":
		if n["style"] == "chip" {
			n["style"] = "label"
		}
	}
	kids, _ := n["children"].([]any)
	for _, k := range kids {
		plainNode(k, sheets)
	}
}

// plainChildren leaves out the symbols an older gateway does not know and
// turns each run of sheet buttons into one list.
func plainChildren(kids []any, sheets bool) []any {
	kept := make([]any, 0, len(kids))
	var run []any
	flush := func() {
		if len(run) == 0 {
			return
		}
		if sheets {
			first, _ := run[0].(map[string]any)["id"].(string)
			kept = append(kept, map[string]any{"type": "list", "id": first + "-open", "items": run})
		}
		run = nil
	}
	for _, k := range kids {
		m, _ := k.(map[string]any)
		if m != nil && m["type"] == "action" && m["sheet"] != nil {
			row := map[string]any{"id": m["action_id"], "title": m["label"], "sheet": m["sheet"]}
			run = append(run, row)
			continue
		}
		flush()
		if m != nil && m["type"] == "icon" {
			if name, _ := m["name"].(string); richIcon(name) || actionIcon(name) {
				continue
			}
		}
		kept = append(kept, k)
	}
	flush()
	return kept
}

func plainRow(row map[string]any) {
	if name, _ := row["icon"].(string); richIcon(name) {
		delete(row, "icon")
		if old := plainIcon[name]; old != "" {
			row["icon"] = old
		}
	}
	sub, _ := row["subtitle"].(string)
	if lead, _ := row["lead"].(string); lead != "" {
		if _, has := row["meta"]; !has {
			row["meta"] = lead
		} else {
			sub = join(lead, " · ", sub)
		}
	}
	if value, _ := row["value"].(string); value != "" {
		if _, has := row["badge"]; !has {
			row["badge"] = value
		} else {
			sub = join(sub, " · ", value)
		}
		if detail, _ := row["value_detail"].(string); detail != "" {
			sub = join(sub, " · ", detail)
		}
	}
	if sub != "" {
		row["subtitle"] = sub
	}
	delete(row, "lead")
	delete(row, "value")
	delete(row, "value_detail")
	delete(row, "image")
}

// join puts sep between a and b when both are there.
func join(a, sep, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + sep + b
}

// NoSheets takes out of a scene everything that opens a sheet: rows'
// `sheet` and `input_text`, and buttons that open one. It is for a gateway
// that did not list protocol.CapSheet; Plain with sheets false does the
// same.
func NoSheets(root any) (any, error) {
	raw, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	noSheets(out)
	return out, nil
}

func noSheets(x any) {
	n, ok := x.(map[string]any)
	if !ok {
		return
	}
	if n["type"] == "list" {
		items, _ := n["items"].([]any)
		for _, it := range items {
			if row, ok := it.(map[string]any); ok {
				delete(row, "sheet")
				delete(row, "input_text")
			}
		}
	}
	kids, ok := n["children"].([]any)
	if !ok {
		return
	}
	kept := kids[:0]
	for _, k := range kids {
		if m, _ := k.(map[string]any); m != nil && m["type"] == "action" && m["sheet"] != nil {
			continue
		}
		noSheets(k)
		kept = append(kept, k)
	}
	n["children"] = kept
}
