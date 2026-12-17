//go:build !unix

package lock

import (
	"errors"
	"time"
)

// DefaultWait is how long Acquire waits when given no time of its own.
const DefaultWait = 10 * time.Second

// ErrBusy is returned when another process held the lock for the whole
// wait.
var ErrBusy = errors.New("busy: another process is still using it")

// Acquire does nothing where there is no flock: the gateway runs on unix.
func Acquire(path string, wait time.Duration) (unlock func(), err error) {
	return func() {}, nil
}
