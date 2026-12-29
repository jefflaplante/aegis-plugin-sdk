package protocol

import "testing"

func TestMemberPrincipal(t *testing.T) {
	for p, want := range map[string]string{"m_alice": "m_alice", "owner": "", "system": "", "": "", "m_": ""} {
		if got := (CallContext{Principal: p}).Member(); got != want {
			t.Errorf("%q: member %q, want %q", p, got, want)
		}
	}
	if MemberPrincipal("bob") != "m_bob" {
		t.Error("MemberPrincipal")
	}
}
