package scene

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLongForms(t *testing.T) {
	form := func() Node {
		return Form("New", "Send", EmailField("to", "To"), Optional(TextField("cc", "Cc")), LongField("text", "Message"))
	}
	args := map[string]any{"to": "{{form.to}}", "cc": "{{form.cc}}", "text": "{{form.text}}"}
	root := VStack(8, With(Button("new", "New", "send", args), "form", form()),
		Node{"type": "list", "id": "l", "items": []Node{Item("a", "A")}, "trailing": []string{"r"},
			"actions": []Node{With(RowAction("r", "Reply", "edit", "", "keep", "send", args), "form", form())}})
	if bad := Check(root, nil); len(bad) > 0 {
		t.Fatalf("%v", bad)
	}
	plain, err := NoLongForms(root)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(plain)
	for _, word := range []string{"multiline", `"content"`, "submit"} {
		if strings.Contains(string(raw), word) {
			t.Errorf("%s left in %s", word, raw)
		}
	}
	if strings.Count(string(raw), `"kind":"text"`) != 6 || !strings.Contains(string(raw), `"optional":true`) {
		t.Errorf("%s", raw)
	}
	for name, f := range map[string]Node{
		"long submit": Form("x", strings.Repeat("s", 25), TextField("to", "To")),
		"content":     Form("x", "", With(TextField("to", "To"), "content", "phone")),
		"kind":        Form("x", "", Node{"name": "to", "label": "To", "kind": "time", "multiline": true}),
	} {
		if bad := Check(With(Button("b", "B", "send", map[string]any{"to": "{{form.to}}"}), "form", f), nil); len(bad) == 0 {
			t.Errorf("%s was accepted", name)
		}
	}
}
