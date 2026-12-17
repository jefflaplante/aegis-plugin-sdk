package protocol

import (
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
