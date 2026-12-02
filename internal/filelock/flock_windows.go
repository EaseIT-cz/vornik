//go:build windows

package filelock

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// The Windows counterparts of flock (GitHub #672 stage 2, design 25 §E2
// item 3): an exclusive LockFileEx lock on the file's first byte. Exclusive
// still refuses when the lock fails; WithExclusive stays best-effort.

// lockFile takes the lock, blocking until it is free. Windows documents
// that a blocking LockFileEx can still fail with ERROR_LOCK_VIOLATION; then
// Exclusive refuses and WithExclusive runs unlocked, its best-effort
// contract, as on a Unix filesystem without flock (review c942 F1). Do not
// "fix" that by spinning here: WithExclusiveContext already retries.
func lockFile(f *os.File) error {
	var ol windows.Overlapped
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &ol)
}

// tryLockFile takes it without waiting; busy reports another holder.
func tryLockFile(f *os.File) (busy bool, err error) {
	var ol windows.Overlapped
	err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol)
	return errors.Is(err, windows.ERROR_LOCK_VIOLATION), err
}

// unlockFile releases it.
func unlockFile(f *os.File) error {
	var ol windows.Overlapped
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ol)
}
