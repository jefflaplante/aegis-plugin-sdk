package datadir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

func TestResolve(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	private := Spec{Tool: "acme", PluginData: true}
	shared := Spec{Tool: "acme"}

	t.Setenv(protocol.EnvDataDir, "")
	t.Setenv("ACME_DIR", "")
	if dir, source := private.Resolve(""); dir != filepath.Join(home, ".local", "share", "acme") ||
		source != "default (no --dir, $CONDUIT_PLUGIN_DATA or $ACME_DIR)" {
		t.Errorf("default: %s (%s)", dir, source)
	}
	t.Setenv("ACME_DIR", "/own")
	if dir, source := private.Resolve(""); dir != "/own" || source != "$ACME_DIR" {
		t.Errorf("own variable: %s (%s)", dir, source)
	}
	t.Setenv(protocol.EnvDataDir, "/gateway")
	if dir, _ := private.Resolve(""); dir != "/gateway" {
		t.Errorf("a private store follows the gateway, got %s", dir)
	}
	if dir, _ := shared.Resolve(""); dir != "/own" {
		t.Errorf("one home never reads the gateway's directory, got %s", dir)
	}
	if dir, source := private.Resolve("/flag"); dir != "/flag" || source != "--dir" {
		t.Errorf("the flag wins: %s (%s)", dir, source)
	}
}

func TestReport(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ACME_DIR", "")
	t.Setenv(protocol.EnvDataDir, "")
	t.Setenv(protocol.EnvPlugin, "")

	// A second store at the default place, while this run uses another.
	other := filepath.Join(home, ".local", "share", "acme")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "tasks.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	used := t.TempDir()
	text := Spec{Tool: "acme", PluginData: true}.Report(used, "1", "tasks.json").Text()
	for _, want := range []string{used, "--dir", other} {
		if !strings.Contains(text, want) {
			t.Errorf("the report does not mention %s:\n%s", want, text)
		}
	}
	if text := (Spec{Tool: "acme"}).Report(used, "1").Text(); !strings.Contains(text, "does not read $CONDUIT_PLUGIN_DATA") {
		t.Errorf("one home says it ignores the gateway's directory:\n%s", text)
	}
	// As a plugin with no private directory, a private store warns.
	t.Setenv(protocol.EnvPlugin, "acme")
	if text := (Spec{Tool: "acme", PluginData: true}).Report("", "1").Text(); !strings.Contains(text, "private_data") {
		t.Errorf("no warning about private_data:\n%s", text)
	}
}

func TestReportSharedDefaultNote(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ACME_DIR", "")
	t.Setenv(protocol.EnvDataDir, "")
	t.Setenv(protocol.EnvPlugin, "")
	private := Spec{Tool: "acme", PluginData: true}
	const note = "shared default location"
	if text := private.Report("", "1").Text(); !strings.Contains(text, note) || !strings.Contains(text, "set --dir or $ACME_DIR") {
		t.Errorf("a hand run at the default should say so:\n%s", text)
	}
	if text := private.Report("/flag", "1").Text(); strings.Contains(text, note) {
		t.Errorf("a run with --dir is not at the default:\n%s", text)
	}
	t.Setenv("ACME_DIR", "/own")
	if text := private.Report("", "1").Text(); strings.Contains(text, note) {
		t.Errorf("a run with $ACME_DIR is not at the default:\n%s", text)
	}
}

// A member's instance uses its private directory whatever else is named,
// and never falls back to a place of the owner's.
func TestResolveForMember(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ACME_DIR", "/own")
	t.Setenv(protocol.EnvMember, "m_alice")
	t.Setenv(protocol.EnvDataDir, "/alice")
	for _, s := range []Spec{{Tool: "acme"}, {Tool: "acme", PluginData: true}} {
		if dir, source := s.Resolve("/flag"); dir != "/alice" || !strings.Contains(source, "member") {
			t.Errorf("%+v: %s (%s)", s, dir, source)
		}
	}
	t.Setenv(protocol.EnvDataDir, "")
	dir, _ := Spec{Tool: "acme"}.Resolve("/flag")
	if err := os.MkdirAll(dir, 0o700); err == nil {
		t.Errorf("without a private directory it uses %s", dir)
	}
}
