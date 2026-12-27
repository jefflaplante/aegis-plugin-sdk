package scene

import "encoding/json"

// Form asks for a few values before a button runs its tool. submit is what
// the button that sends it says ("Send"); empty leaves it to the client.
// Put it on a button with With(button, "form", form), and give every field
// to the tool as "{{form.<name>}}".
func Form(title, submit string, fields ...Node) Node {
	f := Node{"title": title, "fields": fields}
	if submit != "" {
		f["submit"] = submit
	}
	return f
}

// TextField is a line of text, at most 500 characters.
func TextField(name, label string) Node {
	return Node{"name": name, "label": label, "kind": "text"}
}

// EmailField is a line that holds mail addresses.
func EmailField(name, label string) Node {
	return With(TextField(name, label), "content", "email")
}

// LongField is a text of several lines, at most 10,000 characters. For a
// client that does not draw it, it is a line of text.
func LongField(name, label string) Node {
	return With(TextField(name, label), "multiline", true)
}

// Optional lets a text field be left empty.
func Optional(field Node) Node { return With(field, "optional", true) }

// NoLongForms takes the form additions out of a scene, for a gateway that
// did not list protocol.CapForms.
func NoLongForms(root any) (any, error) {
	raw, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	noLongForms(out)
	return out, nil
}

func noLongForms(x any) {
	n, ok := x.(map[string]any)
	if !ok {
		return
	}
	plainForm(n)
	compose, _ := n["compose"].(map[string]any)
	for _, list := range []any{n["actions"], compose["actions"]} {
		actions, _ := list.([]any)
		for _, a := range actions {
			if a, ok := a.(map[string]any); ok {
				plainForm(a)
			}
		}
	}
	kids, _ := n["children"].([]any)
	for _, k := range kids {
		noLongForms(k)
	}
}

func plainForm(holder map[string]any) {
	form, ok := holder["form"].(map[string]any)
	if !ok {
		return
	}
	delete(form, "submit")
	fields, _ := form["fields"].([]any)
	for _, f := range fields {
		if f, ok := f.(map[string]any); ok {
			delete(f, "multiline")
			delete(f, "content")
		}
	}
}
