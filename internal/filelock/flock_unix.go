//go:build unix

package filelock

import (
	"errors"
	"os"
	"syscall"
)

// lockFile takes an exclusive flock on f, blocking until it is free.
func lockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) }

// tryLockFile takes it without waiting. busy reports that another holder
// has it (or the call was interrupted), so the caller may retry; any other
// error is a failure to lock at all.
func tryLockFile(f *os.File) (busy bool, err error) {
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR), err
}

// unlockFile releases it.
func unlockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
