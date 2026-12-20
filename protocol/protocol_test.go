package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func yes() *bool { b := true; return &b }
func no() *bool  { b := false; return &b }

func TestAttended(t *testing.T) {
	cases := []struct {
		origin      string
		interactive *bool
		marked      bool
		want        bool
	}{
		{OriginAgent, yes(), true, true},
		{OriginAgent, no(), false, false},
		{OriginAgent, nil, true, false},
		{OriginAgent, nil, false, true},
		{OriginTap, nil, true, true},
		{OriginDevice, nil, true, true},
		{OriginTimer, nil, false, false},
	}
	for _, c := range cases {
		cc := CallContext{Origin: c.origin, Interactive: c.interactive}
		if got := cc.Attended(c.marked); got != c.want {
			t.Errorf("%s interactive=%v marked=%v: attended %v", c.origin, c.interactive, c.marked, got)
		}
	}
	if (CallContext{Origin: OriginAgent}).Marked(false) != nil {
		t.Error("nothing is known when the gateway does not mark turns and said nothing")
	}
	if m := (CallContext{Origin: OriginAgent}).Marked(true); m == nil || *m {
		t.Error("silence from a gateway that marks turns is unattended")
	}
}

const good = `{"protocol":1,"name":"acme","version":"1","description":"Acme.",
 "tools":[{"name":"add","description":"Add.","input_schema":{"type":"object","properties":{}},"effect":"write","changes":["today"]}],
 "views":[{"name":"today","title":"Today","description":"Open tasks."}]}`

func TestParseManifest(t *testing.T) {
	if _, err := ParseManifest("acme", []byte(good)); err != nil {
		t.Fatal(err)
	}
	bad := map[string]string{
		"another name":      strings.Replace(good, `"name":"acme"`, `"name":"other"`, 1),
		"protocol":          strings.Replace(good, `"protocol":1`, `"protocol":2`, 1),
		"effect":            strings.Replace(good, `"effect":"write"`, `"effect":"maybe"`, 1),
		"undeclared view":   strings.Replace(good, `["today"]`, `["week"]`, 1),
		"tool name":         strings.Replace(good, `"name":"add"`, `"name":"Add-It"`, 1),
		"schema not object": strings.Replace(good, `"type":"object"`, `"type":"string"`, 1),
		"not json":          "manifest",
	}
	for what, text := range bad {
		if _, err := ParseManifest("acme", []byte(text)); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}
}

func TestViewResultValidate(t *testing.T) {
	ok := ViewResult{OK: true, Root: map[string]any{"type": "text", "value": "x"}, Span: 2, Detail: "3 open"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, v := range []ViewResult{
		{OK: true},
		{OK: true, Root: ok.Root, Span: 5},
		{OK: true, Root: ok.Root, Detail: strings.Repeat("x", 41)},
		{OK: true, Root: ok.Root, Detail: "two\nlines"},
	} {
		if err := v.Validate(); err == nil {
			t.Errorf("accepted %+v", v)
		}
	}
}

func TestAttendedMarkOverrides(t *testing.T) {
	// The gateway's own judgement wins when present: the timer is never
	// attended, the owner's hands always are, whatever the origin rules say.
	if cc := (CallContext{Origin: OriginTimer, AttendedMark: yes()}); !cc.Attended(false) {
		t.Error("attended mark true must win over the timer's false")
	}
	if cc := (CallContext{Origin: OriginTap, AttendedMark: no()}); cc.Attended(false) {
		t.Error("attended mark false must win over the tap's true")
	}
	// Without a mark the old rules hold.
	if cc := (CallContext{Origin: OriginTimer, Interactive: nil}); cc.Attended(false) {
		t.Error("timer without a mark is unattended")
	}
}

func TestToolWireFields(t *testing.T) {
	data, err := json.Marshal(Tool{Name: "list", DataInMessage: true, Origins: []string{OriginTap, OriginCLI}})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if m["data_in_message"] != true || m["origins"] == nil {
		t.Fatalf("wire fields missing: %s", data)
	}
	// A manifest from a gateway that predates the fields still decodes.
	var tool Tool
	if err := json.Unmarshal([]byte(`{"name":"list","effect":"read"}`), &tool); err != nil {
		t.Fatal(err)
	}
	if tool.DataInMessage || tool.Origins != nil {
		t.Error("zero values leaked into a decoded old manifest")
	}
}

func TestOriginRules(t *testing.T) {
	if !OriginAllowed(nil, OriginAgent) || !OriginAllowed([]string{}, OriginAgent) {
		t.Error("an empty list, nil or not, lets anyone call: the wire drops it")
	}
	if OriginAllowed([]string{OriginTap}, OriginAgent) || !OriginAllowed([]string{OriginTap}, OriginTap) {
		t.Error("a list lets only its origins call")
	}
	if !strings.Contains(OriginRefusal("clear", OriginAgent), "This is final") ||
		OriginRefusal("clear", OriginTimer) != "clear may not be called from origin timer" {
		t.Error("refusal wording")
	}
	for _, c := range []struct {
		origin      string
		interactive bool
		want        bool
	}{
		{OriginTap, false, true}, {OriginCLI, false, true}, {OriginDevice, false, true},
		{OriginTimer, true, false}, {OriginAgent, false, false}, {OriginAgent, true, true}, {"bogus", true, false},
	} {
		if got := AttendedFor(c.origin, c.interactive); got != c.want {
			t.Errorf("AttendedFor(%s, %v) = %v", c.origin, c.interactive, got)
		}
	}
}

func TestValidateOrigins(t *testing.T) {
	m := &Manifest{Protocol: Version, Name: "acme", Description: "Acme.", Tools: []Tool{{
		Name: "add", Description: "Add.", Effect: EffectWrite,
		InputSchema: map[string]any{"type": "object"}, Origins: []string{"taps"},
	}}}
	if err := m.Validate(""); err == nil || !strings.Contains(err.Error(), `unknown origin "taps"`) {
		t.Fatalf("a misspelt origin must not load: %v", err)
	}
	m.Tools[0].Origins = []string{OriginTap, OriginCLI}
	if err := m.Validate(""); err != nil {
		t.Fatal(err)
	}
}
