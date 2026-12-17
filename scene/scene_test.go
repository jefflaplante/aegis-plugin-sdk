package scene

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

var manifest = &protocol.Manifest{
	Protocol: 1, Name: "acme",
	Tools: []protocol.Tool{
		{Name: "complete", Effect: "write", InputSchema: map[string]any{"type": "object",
			"properties": map[string]any{"id": map[string]any{"type": "string"}}}},
		{Name: "volume", Effect: "write", InputSchema: map[string]any{"type": "object",
			"properties": map[string]any{"level": map[string]any{"type": "number"}}}},
		{Name: "add", Effect: "write", InputSchema: map[string]any{"type": "object",
			"properties": map[string]any{"text": map[string]any{"type": "string"}}}},
	},
	Views: []protocol.View{{Name: "today"}, {Name: "task", Sheet: true}},
}

func problems(t *testing.T, root any) string {
	t.Helper()
	return strings.Join(Check(root, manifest), "\n")
}

func TestCheckAcceptsBuilders(t *testing.T) {
	root := VStack(8,
		Headline("12", "open"),
		HStack(6, Chip("Late", "warn"), Icon("flame", "s", "accent")),
		Figures(Symbol(Figure("Open", "12", "", "of 20"), "target", "ok")),
		Chart("bar", []string{"Mon", "Tue"}, Series{Name: "Done", Values: []float64{1, 2}}),
		Progress(0.4),
		Button("go", "Finish", "complete", map[string]any{"id": "t1"}),
		SheetButton("open-t1", "Open", "task", map[string]any{"id": "t1"}),
		Slider("vol", "Volume", 40, 0, 100, 5, "volume", map[string]any{"level": "{{input.value}}"}),
		With(List("rows", With(Item("t1", "Order anvils"), "ref", "t1", "lead", "09:30", "value", "3")),
			"actions", []Node{RowAction("done", "Done", "check", "ok", "remove", "complete", map[string]any{"id": "{{item.ref}}"})},
			"leading", []string{"done"},
			"compose", Compose("Add", "add", map[string]any{"text": "{{input.text}}"})),
		Caption("as of 09:30"),
	)
	if got := problems(t, root); got != "" {
		t.Fatalf("problems:\n%s", got)
	}
}

func TestCheckFindsMistakes(t *testing.T) {
	cases := map[string]Node{
		"is not one a plugin's tile may use": {"type": "sparkle"},
		"tone":                               With(Text("x", ""), "tone", "loud"),
		"is not a tool":                      Button("b", "Go", "explode", nil),
		"takes no argument":                  Button("b", "Go", "complete", map[string]any{"task": "t1"}),
		"{{input.value}}":                    Slider("vol", "Volume", 1, 0, 10, 1, "volume", map[string]any{"level": 3}),
		"does not mark as a sheet":           SheetButton("s", "Open", "today", nil),
		"needs an id":                        With(List("", Item("a", "A")), "compose", Compose("Add", "add", map[string]any{"text": "{{input.text}}"})),
		"not one of the list's":              With(List("l", Item("a", "A")), "leading", []string{"gone"}),
		"invalid or repeated":                List("l", Item("a", "A"), Item("a", "B")),
		"{{input.text}}":                     With(List("l"), "compose", Compose("Add", "add", map[string]any{"text": "fixed"})),
	}
	for want, root := range cases {
		if got := problems(t, root); !strings.Contains(got, want) {
			t.Errorf("want a problem mentioning %q, got:\n%s", want, got)
		}
	}
}

func TestPlain(t *testing.T) {
	root := VStack(8,
		Chip("Late", "warn"),
		Icon("flame", "s", ""),
		Icon("check", "s", ""),
		With(Progress(0.5), "tone", "ok"),
		Chart("dots", nil, Series{Values: []float64{1}, Kind: "dots"}),
		SheetButton("a", "First", "task", map[string]any{"id": "t1"}),
		SheetButton("b", "Second", "task", map[string]any{"id": "t2"}),
		List("rows",
			With(Item("t1", "Order anvils"), "lead", "09:30", "value", "3", "value_detail", "kg", "icon", "pill",
				"sheet", Sheet("task", map[string]any{"id": "t1"})),
			With(Item("t2", "Paint"), "lead", "10:00", "meta", "taken", "subtitle", "Tunnel")),
	)
	for _, sheets := range []bool{true, false} {
		out, err := Plain(root, sheets)
		if err != nil {
			t.Fatal(err)
		}
		if got := problems(t, out); got != "" {
			t.Errorf("sheets=%v: the plain scene has problems:\n%s", sheets, got)
		}
		raw, _ := json.Marshal(out)
		text := string(raw)
		for _, gone := range []string{`"chip"`, `"flame"`, `"lead"`, `"value_detail"`, `"dots"`, `"pill"`} {
			if strings.Contains(text, gone) {
				t.Errorf("sheets=%v: still has %s", sheets, gone)
			}
		}
		for _, kept := range []string{`"check"`, `"meta":"09:30"`, `"badge":"3"`, `"subtitle":"10:00 · Tunnel"`, `"bujo-task"`} {
			if !strings.Contains(text, kept) {
				t.Errorf("sheets=%v: lost %s in %s", sheets, kept, text)
			}
		}
		if has := strings.Contains(text, `"a-open"`) && strings.Contains(text, `"sheet"`); has != sheets {
			t.Errorf("sheets=%v: sheet rows present=%v", sheets, has)
		}
	}
	// The input is left as it was drawn.
	if raw, _ := json.Marshal(root); !strings.Contains(string(raw), `"chip"`) {
		t.Error("Plain changed its input")
	}
}

func TestPlainDropsActionIconNodes(t *testing.T) {
	out, err := Plain(VStack(4, Icon("speaker", "s", ""), Icon("sun", "s", ""),
		Symbol(Metric("Load", "3", "", ""), "dumbbell", "ok"),
		RoundButton("p", "Play", "play", "complete", map[string]any{"id": "t1"})), true)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	if s := string(raw); strings.Contains(s, "speaker") || strings.Contains(s, "dumbbell") || !strings.Contains(s, "sun") || !strings.Contains(s, `"icon":"play"`) {
		t.Errorf("got %s", s)
	}
}

func TestFormFieldInsideAnArgument(t *testing.T) {
	b := With(Button("quiet", "Quiet hours", "add", map[string]any{"text": "{{form.from}}-{{form.to}}"}),
		"form", map[string]any{"title": "Quiet", "fields": []Node{
			{"name": "from", "label": "From", "kind": "time"}, {"name": "to", "label": "To", "kind": "time"}}})
	if got := problems(t, b); got != "" {
		t.Errorf("problems:\n%s", got)
	}
}

func TestNoSheets(t *testing.T) {
	out, err := NoSheets(VStack(4, SheetButton("a", "Open", "task", nil), Chip("x", "ok"),
		List("l", With(Item("t1", "A"), "sheet", Sheet("task", nil)))))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "sheet") || !strings.Contains(string(raw), "chip") {
		t.Errorf("got %s", raw)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"Bench Press (5×5)": "bench-press--5-5", "": "x", "Ünïcode": "n-code"} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}
