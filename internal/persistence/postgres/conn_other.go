//go:build !unix

package postgres

import "syscall"

// readable is not known here. The daemon runs on Linux.
func readable(syscall.RawConn) bool { return false }
