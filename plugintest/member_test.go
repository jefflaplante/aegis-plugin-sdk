package plugintest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const envPlugin = `#!/bin/sh
case "$2" in
manifest) echo '{"protocol":1,"name":"acme","version":"1","description":"A.","tools":[{"name":"env","description":"E.","input_schema":{"type":"object"},"effect":"read"}]}';;
call) cat > req; env > env; pwd > pwd; echo '{"ok":true,"content":"ok"}';;
esac
`

func TestMemberInstance(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "acme")
	if err := os.WriteFile(bin, []byte(envPlugin), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("USER", "the-owner")
	dir := t.TempDir()
	g := &Gateway{Path: bin, Name: "acme", Member: "m_alice", DataDir: dir}
	if _, err := g.Agent("env", nil, true); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	env := read("env")
	for _, want := range []string{"CONDUIT_PLUGIN_MEMBER=m_alice\n", "HOME=" + dir + "\n", "CONDUIT_PLUGIN_DATA=" + dir + "\n"} {
		if !strings.Contains(env, want) {
			t.Errorf("environment lacks %q", want)
		}
	}
	if strings.Contains(env, "the-owner") || !strings.Contains(read("req"), `"principal":"m_alice"`) {
		t.Errorf("env %s\nrequest %s", env, read("req"))
	}
	if _, err := (&Gateway{Path: bin, Name: "acme", Member: "m_alice"}).Manifest(); err == nil {
		t.Error("a member's instance without a directory ran")
	}
}
