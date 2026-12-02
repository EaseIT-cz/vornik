//go:build unix

package spawn

import "syscall"

// startAllowed reports whether this platform may start processes: always.
func startAllowed() error { return nil }

// processGroupAttr puts the started process in its own process group.
func processGroupAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }

// killProcessGroup sends SIGKILL to the process group pid leads.
func killProcessGroup(pid int) error { return syscall.Kill(-pid, syscall.SIGKILL) }
