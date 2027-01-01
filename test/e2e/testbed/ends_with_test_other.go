//go:build (e2e_http || e2e_ui) && !linux

package testbed

import "os/exec"

// endWithTest does nothing here: only Linux can end a process with its parent.
func endWithTest(*exec.Cmd) {}
