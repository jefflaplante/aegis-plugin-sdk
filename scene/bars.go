package scene

import "encoding/json"

// Mark is a tick across a row's bar: what is recommended, what is too much.
type Mark struct {
	At   float64
	Tone string
}

// Part is one stretch of a row's bar.
type Part struct {
	Value float64
	Tone  string
}

// Bar is a list item's `bar`: parts laid one after the other and ticks
// across them, as amounts out of max. What runs past the end is cut there.
// label says it in words. A gateway that does not list protocol.CapBars is
// sent the row without it.
func Bar(max float64, label string, parts []Part, marks ...Mark) Node {
	if max <= 0 {
		return nil
	}
	left := 1.0
	ps, ms := []Node{}, []Node{}
	for _, p := range parts {
		v := min(p.Value/max, left)
		if v <= 0 && len(parts) > 1 {
			continue
		}
		v = share(v)
		left -= v
		ps = append(ps, toned(Node{"value": v}, p.Tone))
	}
	if len(ps) == 0 {
		ps = append(ps, Node{"value": 0.0})
	}
	for _, m := range marks {
		if at := m.At / max; at > 0 && at <= 1 {
			ms = append(ms, toned(Node{"at": share(at)}, m.Tone))
		}
	}
	n := Node{"parts": ps}
	if len(ms) > 0 {
		n["marks"] = ms
	}
	if label != "" {
		n["label"] = label
	}
	return n
}

// share is a share of a bar to a thousandth, 0 to 1.
func share(v float64) float64 { return float64(int(max(0, min(1, v))*1000)) / 1000 }

func toned(n Node, tone string) Node {
	if tone != "" {
		n["tone"] = tone
	}
	return n
}

// NoBars takes the bar additions out of a scene, for a gateway that did not
// list protocol.CapBars: rows lose their `bar`, charts their `limit`, and
// stacked bars become one series, the total of each point.
func NoBars(root any) (any, error) {
	raw, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	noBars(out)
	return out, nil
}

func noBars(x any) {
	n, ok := x.(map[string]any)
	if !ok {
		return
	}
	switch n["type"] {
	case "list":
		items, _ := n["items"].([]any)
		for _, it := range items {
			if row, ok := it.(map[string]any); ok {
				delete(row, "bar")
			}
		}
	case "chart":
		stacked, _ := n["stacked"].(bool)
		delete(n, "stacked")
		delete(n, "limit")
		if stacked {
			n["series"] = []any{total(n)}
		}
	}
	kids, _ := n["children"].([]any)
	for _, k := range kids {
		noBars(k)
	}
}

func total(chart map[string]any) map[string]any {
	sum := []float64{}
	one := map[string]any{}
	series, _ := chart["series"].([]any)
	for _, s := range series {
		m, _ := s.(map[string]any)
		if t, ok := m["tone"]; ok && one["tone"] == nil {
			one["tone"] = t
		}
		values, _ := m["values"].([]any)
		for i, v := range values {
			f, _ := v.(float64)
			if i == len(sum) {
				sum = append(sum, 0)
			}
			sum[i] += f
		}
	}
	one["values"] = sum
	return one
}
