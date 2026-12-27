package protocol

import "testing"

// Who wrote a call: a tap may carry the agent's words, which the owner
// approved from a card that shows only a part of them.
func TestOwnHand(t *testing.T) {
	for _, c := range []struct {
		origin, root  string
		own, forAgent bool
	}{
		{OriginTap, OriginTap, true, false},
		{OriginTap, OriginAgent, false, true},
		{OriginTap, "", false, false}, // an older gateway does not say
		{OriginCLI, "", true, false},
		{OriginCLI, OriginAgent, false, true},
		{OriginAgent, "", false, true},
		{OriginTimer, "", false, false},
	} {
		cc := CallContext{Origin: c.origin, RootOrigin: c.root}
		if cc.OwnHand() != c.own || cc.ForAgent() != c.forAgent {
			t.Errorf("%+v: own %v, for the agent %v", c, cc.OwnHand(), cc.ForAgent())
		}
	}
}
