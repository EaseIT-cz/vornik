//go:build unix

// Package fileowner reads a file's owner and inode from its FileInfo, where
// the platform has them (GitHub #672 stage 2, design 25 §E2 item 3). ok is
// false where it does not (Windows), and each caller keeps the answer it
// already gives a FileInfo without a Unix stat: refuse, report, or skip.
package fileowner

import (
	"os"
	"syscall"
)

// UID is the owner's numeric user id.
func UID(fi os.FileInfo) (uid int, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}

// Owner is the owner's numeric user and group ids.
func Owner(fi os.FileInfo) (uid, gid int, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}

// Inode is the file's inode number.
func Inode(fi os.FileInfo) (ino uint64, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Ino), true //nolint:unconvert // Ino is uint32 on some Unix platforms
}
