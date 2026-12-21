package playbook

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1217 (found at production, 2026-12-21): every agent step failed
// with "contract mount unusable … running as uid:gid 1000:1000", and task
// explain pointed only at podman_config, which does not examine the run-as
// user. The runtime_error remediation names the log line and the fix.
// Lower because: task explain renders this entry; the text is the fix.
func TestRuntimeErrorRemediation1217_NamesTheRunAsUser(t *testing.T) {
	text := strings.Join(Lookup(persistence.TaskFailureClassRuntimeError).Suggestions, " ")
	for _, want := range []string{"contract mount unusable", "runtime.run_as_user", "agent_image_uid", "restart"} {
		if !strings.Contains(text, want) {
			t.Errorf("runtime_error remediation lacks %q", want)
		}
	}
}
