//go:build windows

package spawn

// GitHub #672 stage 2 (design 25 §E2 item 3): on Windows every start
// refuses, with the platform named. Compiled for Windows by
// scripts/vornikctl-windows-build_test.sh; run by the Windows install run.

import (
	"context"
	"errors"
	"testing"
)

func TestProc672_EveryStartRefusesOnWindows(t *testing.T) {
	c := newCmd(context.Background(), KindConfiguredProgram, "cmd.exe", []string{"/c", "echo"})
	if err := c.Start(); !errors.Is(err, errNoProcessesOnWindows) {
		t.Errorf("Start: %v", err)
	}
	if err := c.Run(); !errors.Is(err, errNoProcessesOnWindows) {
		t.Errorf("Run: %v", err)
	}
	if _, err := c.Output(); !errors.Is(err, errNoProcessesOnWindows) {
		t.Errorf("Output: %v", err)
	}
	if _, err := c.CombinedOutput(); !errors.Is(err, errNoProcessesOnWindows) {
		t.Errorf("CombinedOutput: %v", err)
	}
	if c.Started() {
		t.Errorf("a refused command reports started")
	}
}

// Review fc31 F3: the one start that does not go through Cmd refuses too.
func TestProc672_TheOperatorGitConfigReadRefusesOnWindows(t *testing.T) {
	if _, err := readOperatorGitConfig(context.Background(), "global"); !errors.Is(err, errNoProcessesOnWindows) {
		t.Errorf("readOperatorGitConfig: %v", err)
	}
}
