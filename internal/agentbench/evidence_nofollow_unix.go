//go:build !windows

package agentbench

import "syscall"

// noFollow makes an evidence file's open refuse a symlink (GitHub #1001).
const noFollow = syscall.O_NOFOLLOW
