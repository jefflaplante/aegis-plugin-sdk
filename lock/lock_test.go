//go:build unix

package lock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAcquire(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{dir, filepath.Join(dir, "lock")} {
		unlock, err := Acquire(path, 0)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if _, err := Acquire(path, 100*time.Millisecond); !errors.Is(err, ErrBusy) {
			t.Fatalf("%s: a held lock should be busy, got %v", path, err)
		}
		if waited := time.Since(start); waited < 100*time.Millisecond || waited > 2*time.Second {
			t.Errorf("waited %s", waited)
		}
		if _, err := Acquire(path, NoWait); !errors.Is(err, ErrBusy) {
			t.Fatalf("%s: NoWait on a held lock should be busy, got %v", path, err)
		}
		unlock()
		again, err := Acquire(path, 100*time.Millisecond)
		if err != nil {
			t.Fatalf("%s: a released lock should be free: %v", path, err)
		}
		again()
	}
	if info, err := os.Stat(filepath.Join(dir, "lock")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the lock file: %v %v", info, err)
	}
	// Nothing to protect yet.
	unlock, err := Acquire(filepath.Join(dir, "missing", "lock"), 0)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}

func TestWaitsForRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	unlock, err := Acquire(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(80 * time.Millisecond); unlock() }()
	second, err := Acquire(path, 5*time.Second)
	if err != nil {
		t.Fatalf("should have got the lock once it was released: %v", err)
	}
	second()
}
