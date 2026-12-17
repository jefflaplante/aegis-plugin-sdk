//go:build unix

// Package lock keeps two processes of one tool from changing its files at
// the same moment.
//
// The gateway runs one write call of a plugin at a time, but read calls
// run beside it, `conduit plugins call` and the tool's own command line
// run beside the gateway, and a second gateway may share the directory. So
// a tool holds this lock across every read-change-write.
package lock

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// DefaultWait is how long Acquire waits when given no time of its own. It
// is well inside the gateway's 30 second bound on a call, so a call that
// cannot get the lock says so itself instead of being killed.
const DefaultWait = 10 * time.Second

// NoWait, as Acquire's wait, tries once and answers ErrBusy when another
// process holds the lock.
const NoWait = time.Nanosecond

// ErrBusy is returned when another process held the lock for the whole
// wait.
var ErrBusy = errors.New("busy: another process is still using it")

// Acquire takes an exclusive lock on path and returns the function that
// releases it. The lock is also released when the process exits.
//
// path is a directory (locked itself, so no lock file ends up among its
// files, which matters when they are in git) or a lock file, which is
// created with mode 0600 when it is not there. A directory that does not
// exist is not locked: there is nothing in it to protect yet.
//
// wait bounds the time spent waiting for another holder; zero is
// DefaultWait, NoWait tries once, and a negative value waits for as long
// as it takes.
func Acquire(path string, wait time.Duration) (unlock func(), err error) {
	if wait == 0 {
		wait = DefaultWait
	}
	f, err := open(path)
	if errors.Is(err, os.ErrNotExist) {
		return func() {}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}
	how := syscall.LOCK_EX | syscall.LOCK_NB
	if wait < 0 {
		how = syscall.LOCK_EX
	}
	deadline := time.Now().Add(wait)
	for {
		err = syscall.Flock(int(f.Fd()), how)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, fmt.Errorf("locking %s: %w", path, err)
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("%s is %w", path, ErrBusy)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// open opens a directory as it is, and a file for writing, making it when
// its directory exists.
func open(path string) (*os.File, error) {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return os.Open(path)
	}
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
}
