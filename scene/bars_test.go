package scene

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBar(t *testing.T) {
	text := func(x any) string { raw, _ := json.Marshal(x); return string(raw) }
	got := text(Bar(40, "18 of 20", []Part{{4, "ok"}, {60, "accent"}}, Mark{20, ""}, Mark{100, "warn"}))
	if want := `{"label":"18 of 20","marks":[{"at":0.5}],"parts":[{"tone":"ok","value":0.1},{"tone":"accent","value":0.9}]}`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got := text(Bar(10, "", []Part{{0, "ok"}, {0, "accent"}})); got != `{"parts":[{"value":0}]}` {
		t.Errorf("nothing taken: %s", got)
	}
	if Bar(0, "", nil) != nil {
		t.Error("a bar out of nothing")
	}
}

func TestNoBars(t *testing.T) {
	c := With(Chart("bar", nil, Series{Values: []float64{1, 2}, Tone: "ok"}, Series{Values: []float64{10, 0}}), "stacked", true, "limit", Node{"value": 9})
	root := VStack(8, List("l", With(Item("a", "A"), "bar", Bar(2, "", []Part{{1, ""}}))), c)
	out, err := NoBars(root)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	if s := string(raw); strings.Contains(s, `"bar":{`) || strings.Contains(s, "limit") || strings.Contains(s, "stacked") || !strings.Contains(s, `"series":[{"tone":"ok","values":[11,2]}]`) {
		t.Error(s)
	}
	if raw, _ := json.Marshal(root); !strings.Contains(string(raw), "stacked") {
		t.Error("NoBars changed its input")
	}
}
