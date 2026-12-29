package protocol

import (
	"strings"
	"testing"
)

func TestSignIn(t *testing.T) {
	input := map[string]any{"type": "object"}
	for name, c := range map[string]struct {
		tool Tool
		want string
	}{
		"good":        {Tool{Name: "sign_in", Effect: EffectWrite, Origins: []string{OriginCLI}}, ""},
		"for all":     {Tool{Name: "sign_in", Effect: EffectWrite}, "one origin"},
		"for the tap": {Tool{Name: "sign_in", Effect: EffectWrite, Origins: []string{OriginCLI, OriginTap}}, "one origin"},
		"a read":      {Tool{Name: "sign_in", Effect: EffectRead, Origins: []string{OriginCLI}}, "write tool"},
		"not there":   {Tool{Name: "other", Effect: EffectWrite}, "unknown tool"},
	} {
		c.tool.Description, c.tool.InputSchema = "Signs in.", input
		m := Manifest{Protocol: Version, Name: "acme", Description: "Acme.", Tools: []Tool{c.tool}, SignIn: "sign_in"}
		err := m.Validate("")
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
