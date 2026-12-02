//go:build windows

package spawn

import (
	"errors"
	"syscall"
)

// errNoProcessesOnWindows is every start's error on Windows. vornikctl ships
// there only as the Claude Desktop extension's bridge, which starts no
// process; no Windows process-group or kill semantics are invented (GitHub
// #672 stage 2, design 25 §E2 item 3).
var errNoProcessesOnWindows = errors.New("vornikctl starts no process on Windows: it runs there only as the Claude Desktop extension's bridge")

func startAllowed() error { return errNoProcessesOnWindows }

func processGroupAttr() *syscall.SysProcAttr { return nil }

func killProcessGroup(int) error { return errNoProcessesOnWindows }
