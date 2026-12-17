package plugintest

import (
	"os"
	"path/filepath"
	"testing"
)

// A test that moves HOME before building must still be able to clean up
// its temporary directories: no Go cache may land in the moved HOME.
func TestBuildKeepsGoCachesOutOfAMovedHome(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a plugin")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	bin := Build(t, "github.com/jefflaplante/aegis-plugin-sdk/example/acme/cmd/acme")
	if err := checkExecutable(bin); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"go", filepath.Join("Library", "Caches"), ".cache"} {
		if _, err := os.Stat(filepath.Join(home, p)); err == nil {
			t.Errorf("go wrote %s into the moved HOME", p)
		}
	}
}
