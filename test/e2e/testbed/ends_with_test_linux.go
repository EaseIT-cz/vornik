//go:build e2e_http || e2e_ui

package testbed

import (
	"os/exec"
	"syscall"
)

// endWithTest makes Linux kill cmd's process, frozen or not, when the thread
// that started it ends. A killed test runs no cleanup (#1687).
func endWithTest(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} }
