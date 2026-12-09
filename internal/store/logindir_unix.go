//go:build !windows

// logindir_unix.go — the POSIX flock primitives behind a cswap login sign-in
// profile's owner.lock (DESIGN A30). They are deliberately not filelock's: a
// liveness probe must never create, truncate or follow the lock file, nor
// MkdirAll its parent, or a probe racing a removal could recreate the
// directory it is looking at.

package store

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// openLoginLock opens an existing owner.lock for a liveness probe: read-only,
// never created, and refusing a symlink (O_NOFOLLOW).
func openLoginLock(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
}

// tryLockLoginFile takes a non-blocking exclusive flock on f. It returns
// (false, nil) when another open file description holds the lock — another
// process, or another open in this one, since flock locks are per description.
func tryLockLoginFile(f *os.File) (bool, error) {
	err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return false, nil
	}
	return false, err
}

// unlockLoginFile drops a flock taken by tryLockLoginFile.
func unlockLoginFile(f *os.File) {
	_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
}
